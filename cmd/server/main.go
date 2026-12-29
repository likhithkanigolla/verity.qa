package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"verity-qa/internal/auth"
	"verity-qa/internal/comments"
	"verity-qa/internal/db"
	"verity-qa/internal/defects"
	"verity-qa/internal/excel"
	"verity-qa/internal/executions"
	"verity-qa/internal/library"
	"verity-qa/internal/overview"
	"verity-qa/internal/projects"
	"verity-qa/internal/releases"
	"verity-qa/internal/reports"
	"verity-qa/internal/seed"
	"verity-qa/internal/traceability"
	"verity-qa/internal/users"
	"verity-qa/internal/web"
)

// AppDeps groups the dependencies wired into the HTTP router.
type AppDeps struct {
	BasePath        string
	Renderer        *web.Renderer
	Pinger          db.Pinger
	AuthStore       auth.SessionStore
	UserRepo        users.Repository
	ProjectRepo     projects.Repository
	LibraryRepo     library.Repository
	ExecutionRepo   executions.Repository
	DefectRepo      defects.Repository
	CommentsRepo    comments.Repository
	TraceRepo       traceability.Repository
	ReleaseRepo     releases.Repository
	ReportRepo      reports.Repository
	ExcelHandler    *excel.Handler
	EvidenceStorage *executions.LocalEvidenceStorage
	OverviewRepo    overview.Repository
}

func main() {
	if err := db.LoadDotEnv(".env"); err != nil {
		log.Fatalf("failed to load .env: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	dbCfg, err := db.LoadConfigFromEnv()
	if err != nil {
		log.Fatalf("invalid database configuration: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Connect(ctx, dbCfg)
	if err != nil {
		log.Fatalf("database startup check failed: %v", err)
	}
	defer pool.Close()
	log.Printf("connected to PostgreSQL (%s:%d/%s)", dbCfg.Host, dbCfg.Port, dbCfg.Name)

	if err := db.RunMigrationsUp(dbCfg); err != nil {
		log.Fatalf("database migration failed: %v", err)
	}
	log.Println("database migrations up to date")

	if err := seed.EnsureStarterWorkspace(ctx, pool); err != nil {
		log.Printf("warning: seeding starter workspace: %v", err)
	}

	renderer, err := web.NewRenderer("web/templates")
	if err != nil {
		log.Fatalf("failed to load templates: %v", err)
	}

	evidenceStorage, err := executions.NewLocalEvidenceStorage(os.Getenv("UPLOAD_DIR"))
	if err != nil {
		log.Fatalf("failed to initialize evidence storage: %v", err)
	}

	excelExporter := excel.NewExporter(excel.DefaultTemplatePath, pool)
	projectStore := projects.NewStore(pool)

	basePath := "/verity"
	if rawBase, ok := os.LookupEnv("BASE_PATH"); ok {
		basePath = normalizeBasePath(rawBase)
	}

	router := newRouter(AppDeps{
		BasePath:        basePath,
		Renderer:        renderer,
		Pinger:          pool,
		AuthStore:       auth.NewStore(pool),
		UserRepo:        users.NewStore(pool),
		ProjectRepo:     projectStore,
		LibraryRepo:     library.NewStore(pool),
		ExecutionRepo:   executions.NewStore(pool),
		DefectRepo:      defects.NewStore(pool),
		CommentsRepo:    comments.NewStore(pool),
		TraceRepo:       traceability.NewStore(pool),
		ReleaseRepo:     releases.NewStore(pool),
		ReportRepo:      reports.NewStore(pool),
		ExcelHandler:    excel.NewHandler(excelExporter, pool, projectStore, renderer),
		EvidenceStorage: evidenceStorage,
		OverviewRepo:    overview.NewStore(pool),
	})

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("Verity QA server listening on http://localhost:%s%s/", port, basePath)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down server...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("graceful shutdown failed: %v", err)
	}

	pool.Close()
	log.Println("database pool closed; server stopped cleanly")
}

// newRouter wires middleware, public endpoints, authenticated routes, and admin routes.
func newRouter(deps AppDeps) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(requestLogger)

	basePath := normalizeBasePath(deps.BasePath)
	if basePath == "" {
		mountAppRoutes(r, deps)
		return r
	}

	// Keep operational probes and root redirect at / for Apache / load balancers.
	r.Get("/health", handleHealth)
	r.Get("/ready", handleReady(deps.Pinger))
	r.Get("/", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, basePath+"/", http.StatusFound)
	})
	r.Get(basePath, func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, basePath+"/", http.StatusFound)
	})

	sub := chi.NewRouter()
	mountAppRoutes(sub, deps)
	r.Mount(basePath+"/", http.StripPrefix(basePath, basePathMiddleware(basePath, sub)))
	return r
}

func mountAppRoutes(r chi.Router, deps AppDeps) {
	// Public operational & static routes.
	r.Get("/health", handleHealth)
	r.Get("/ready", handleReady(deps.Pinger))
	fileServer := http.FileServer(http.Dir("web/static"))
	r.Handle("/static/*", http.StripPrefix("/static/", fileServer))

	// Public authentication routes.
	authHandler := auth.NewHandler(deps.AuthStore, deps.Renderer)
	r.Get("/login", authHandler.ShowLogin)
	r.Post("/login", authHandler.HandleLogin)

	// Authenticated routes protected by session auth and CSRF validation.
	r.Group(func(protected chi.Router) {
		protected.Use(auth.RequireAuth(deps.AuthStore))
		protected.Use(auth.CSRFProtection)
		protected.Use(projectContextMiddleware(deps.ProjectRepo))

		protected.Post("/logout", authHandler.HandleLogout)
		protected.Post("/context/project", handleSetProjectContext(normalizeBasePath(deps.BasePath)))

		overviewHandler := overview.NewHandler(deps.OverviewRepo, deps.Renderer)
		projectHandler := projects.NewHandler(deps.ProjectRepo, deps.UserRepo, deps.LibraryRepo, deps.OverviewRepo, deps.Renderer)

		protected.Get("/", func(w http.ResponseWriter, r *http.Request) {
			if actor, ok := auth.UserFromContext(r.Context()); ok && actor.ActiveProjectID > 0 {
				projectHandler.ShowProjectForID(w, r, actor.ActiveProjectID, "overview")
				return
			}
			overviewHandler.ShowOverview(w, r)
		})

		protected.Get("/projects", projectHandler.ListProjects)
		protected.Post("/projects", projectHandler.CreateProject)
		protected.Get("/projects/{id}", projectHandler.ShowProject)
		protected.Post("/projects/{id}/update", projectHandler.UpdateProject)
		protected.Post("/projects/{id}/archive", projectHandler.ArchiveProject)
		protected.Post("/projects/{id}/restore", projectHandler.RestoreProject)
		protected.Post("/projects/{id}/delete", projectHandler.DeleteProject)
		protected.Post("/projects/{id}/members", projectHandler.UpsertMember)
		protected.Post("/projects/{id}/members/{userID}/remove", projectHandler.RemoveMember)
		protected.Post("/projects/{id}/test-cases", projectHandler.AddTestCases)
		protected.Post("/projects/{id}/test-cases/create", projectHandler.CreateTestCase)
		protected.Post("/projects/{id}/test-cases/{tcID}/remove", projectHandler.RemoveTestCase)

		libraryHandler := library.NewHandler(deps.LibraryRepo, deps.Renderer)
		protected.Get("/library", libraryHandler.ListTestCases)
		protected.Post("/library", libraryHandler.CreateTestCase)
		protected.Post("/library/categories", libraryHandler.CreateCategory)
		protected.Post("/library/categories/{id}/delete", libraryHandler.DeleteCategory)
		protected.Get("/library/{id}", libraryHandler.ShowTestCase)
		protected.Post("/library/{id}/update", libraryHandler.UpdateTestCase)
		protected.Post("/library/{id}/archive", libraryHandler.ArchiveTestCase)

		execHandler := executions.NewHandler(deps.ExecutionRepo, deps.ProjectRepo, deps.UserRepo, deps.LibraryRepo, deps.EvidenceStorage, deps.CommentsRepo, deps.Renderer)
		notificationHandler := comments.NewNotificationHandler(deps.CommentsRepo, deps.Renderer, normalizeBasePath(deps.BasePath))
		protected.Get("/notifications", notificationHandler.List)
		protected.Post("/notifications/{id}/open", notificationHandler.Open)
		protected.Get("/executions", execHandler.ListInstances)
		protected.Post("/executions", execHandler.CreateInstance)
		protected.Get("/executions/evidence/{evidenceID}", execHandler.DownloadEvidence)
		protected.Get("/executions/{id}", execHandler.ShowInstance)
		protected.Post("/executions/{id}/update", execHandler.UpdateInstance)
		protected.Post("/executions/{id}/transition", execHandler.TransitionInstance)
		protected.Get("/executions/{id}/library-search", execHandler.SearchLibrary)
		protected.Post("/executions/{id}/cases", execHandler.AddCases)
		protected.Post("/executions/{id}/cases/{caseItemID}/assign", execHandler.AssignCase)
		protected.Post("/executions/{id}/cases/{caseItemID}/remove", execHandler.RemoveCase)
		protected.Get("/executions/{id}/cases/{caseItemID}", execHandler.ShowCaseExecution)
		protected.Post("/executions/{id}/cases/{caseItemID}/run", execHandler.RecordExecution)
		protected.Post("/executions/{id}/cases/{caseItemID}/comments", execHandler.AddComment)
		protected.Post("/executions/{id}/cases/{caseItemID}/edit", execHandler.EditCaseSpec)

		defectHandler := defects.NewHandler(deps.DefectRepo, deps.ProjectRepo, deps.UserRepo, deps.LibraryRepo, deps.EvidenceStorage, deps.CommentsRepo, deps.Renderer)
		protected.Get("/defects", defectHandler.ListDefects)
		protected.Post("/defects", defectHandler.CreateDefect)
		protected.Get("/defects/test-cases/search", defectHandler.SearchTestCases)
		protected.Get("/defects/evidence/{evidenceID}", defectHandler.DownloadEvidence)
		protected.Get("/defects/{id}", defectHandler.ShowDefect)
		protected.Post("/defects/{id}/update", defectHandler.UpdateDefect)
		protected.Post("/defects/{id}/evidence", defectHandler.AddEvidence)
		protected.Post("/defects/{id}/comments", defectHandler.AddComment)

		reportHandler := reports.NewHandler(deps.ReportRepo, deps.ProjectRepo, deps.ExecutionRepo, deps.Renderer)
		protected.Get("/reports", reportHandler.ShowReports)

		traceHandler := traceability.NewHandler(deps.TraceRepo, deps.ProjectRepo, deps.LibraryRepo, deps.Renderer)
		protected.Get("/traceability", traceHandler.ListRequirements)
		protected.Post("/traceability", traceHandler.CreateRequirement)
		protected.Post("/traceability/auto-link", traceHandler.AutoLink)
		protected.Get("/traceability/{id}", traceHandler.ShowRequirement)
		protected.Post("/traceability/{id}/update", traceHandler.UpdateRequirement)
		protected.Post("/traceability/{id}/cases", traceHandler.LinkCases)
		protected.Post("/traceability/{id}/cases/{tcID}/unlink", traceHandler.UnlinkCase)

		releaseHandler := releases.NewHandler(deps.ReleaseRepo, deps.ProjectRepo, deps.ExecutionRepo, deps.Renderer)
		protected.Get("/releases", releaseHandler.ListReleases)
		protected.Post("/releases", releaseHandler.CreateRelease)
		protected.Get("/releases/{id}", releaseHandler.ShowRelease)
		protected.Post("/releases/{id}/update", releaseHandler.UpdateRelease)
		protected.Get("/release", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/releases", http.StatusFound)
		})

		if deps.ExcelHandler != nil {
			protected.Get("/projects/{id}/export", deps.ExcelHandler.ExportProject)
			protected.Get("/executions/{id}/export", deps.ExcelHandler.ExportInstance)
			protected.Get("/library/export", deps.ExcelHandler.ExportLibrary)
			protected.Get("/defects/export", deps.ExcelHandler.ExportDefects)
			protected.Get("/import", deps.ExcelHandler.ShowImport)
			protected.Post("/import", deps.ExcelHandler.HandleImport)
			protected.Post("/import/bulk", deps.ExcelHandler.HandleBulkImport)
			protected.Get("/import/sample/{kind}", deps.ExcelHandler.DownloadSampleCSV)
		}

		// Administrator-only user management routes.
		protected.Group(func(admin chi.Router) {
			admin.Use(auth.RequireAdmin)
			userHandler := users.NewHandler(deps.UserRepo, deps.Renderer)
			admin.Get("/users", userHandler.ListUsers)
			admin.Post("/users", userHandler.CreateUser)
			admin.Post("/users/{id}/update", userHandler.UpdateUser)
			admin.Post("/users/{id}/toggle-active", userHandler.ToggleActive)
		})
	})
}

func normalizeBasePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "/" {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	return strings.TrimRight(s, "/")
}

type basePathResponseWriter struct {
	http.ResponseWriter
	basePath   string
	statusCode int
	buf        bytes.Buffer
	isHTML     bool
	decided    bool
}

func (w *basePathResponseWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true
	for _, hdr := range []string{"Location", "HX-Redirect"} {
		if val := w.Header().Get(hdr); val != "" && strings.HasPrefix(val, "/") &&
			!strings.HasPrefix(val, "//") && val != w.basePath && !strings.HasPrefix(val, w.basePath+"/") {
			w.Header().Set(hdr, w.basePath+val)
		}
	}
	ct := strings.ToLower(w.Header().Get("Content-Type"))
	w.isHTML = strings.Contains(ct, "text/html")
	if w.isHTML {
		w.Header().Del("Content-Length")
	}
}

func (w *basePathResponseWriter) WriteHeader(code int) {
	w.statusCode = code
	w.decide()
	if !w.isHTML {
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *basePathResponseWriter) Write(p []byte) (int, error) {
	if !w.decided {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.decide()
	}
	if w.isHTML {
		return w.buf.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func basePathMiddleware(basePath string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bw := &basePathResponseWriter{ResponseWriter: w, basePath: basePath, statusCode: http.StatusOK}
		next.ServeHTTP(bw, r)
		if bw.isHTML {
			html := rewriteHTMLBasePath(bw.buf.String(), basePath)
			w.Header().Set("Content-Length", strconv.Itoa(len(html)))
			w.WriteHeader(bw.statusCode)
			_, _ = w.Write([]byte(html))
		}
	})
}

func rewriteHTMLBasePath(html, basePath string) string {
	attrs := []string{`href="`, `src="`, `action="`, `hx-get="`, `hx-post="`, `data-url="`}
	for _, attr := range attrs {
		// Temporarily protect already-prefixed and protocol-relative URLs.
		html = strings.ReplaceAll(html, attr+"//", attr+"__PROTO__")
		html = strings.ReplaceAll(html, attr+basePath+"/", attr+"__BASE__/")
		html = strings.ReplaceAll(html, attr+"/", attr+basePath+"/")
		html = strings.ReplaceAll(html, attr+"__BASE__/", attr+basePath+"/")
		html = strings.ReplaceAll(html, attr+"__PROTO__", attr+"//")
	}
	html = strings.Replace(html, "<head>", `<head><meta name="base-path" content="`+basePath+`" />`, 1)
	return html
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status": "ok",
	})
}

func handleReady(pinger db.Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if pinger == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":   "unavailable",
				"database": "unconfigured",
			})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := pinger.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":   "unavailable",
				"database": "unreachable",
			})
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":   "ready",
			"database": "ok",
		})
	}
}

const activeProjectCookieName = "verity_active_project"

func projectContextMiddleware(projectRepo projects.Repository) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor, ok := auth.UserFromContext(r.Context())
			if !ok || actor == nil || projectRepo == nil {
				next.ServeHTTP(w, r)
				return
			}

			var activeID int64
			if c, err := r.Cookie(activeProjectCookieName); err == nil {
				activeID, _ = strconv.ParseInt(strings.TrimSpace(c.Value), 10, 64)
			}

			projs, err := projectRepo.List(r.Context(), actor, "", "", "name")
			if err == nil {
				u := *actor
				opts := make([]auth.ProjectNavOption, 0, len(projs))
				for _, p := range projs {
					if p.Status == "Archived" {
						continue
					}
					opts = append(opts, auth.ProjectNavOption{
						ID:     p.ID,
						Code:   p.Code,
						Name:   p.Name,
						Status: p.Status,
					})
					if activeID > 0 && p.ID == activeID {
						u.ActiveProjectID = p.ID
						u.ActiveProjectCode = p.Code
						u.ActiveProjectName = p.Name
					}
				}
				u.Projects = opts
				r = r.WithContext(auth.WithUser(r.Context(), &u))
			}

			next.ServeHTTP(w, r)
		})
	}
}

func handleSetProjectContext(basePath string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		projID, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("project_id")), 10, 64)
		if projID < 0 {
			projID = 0
		}

		cookiePath := "/"
		if basePath != "" {
			cookiePath = basePath
		}
		http.SetCookie(w, &http.Cookie{
			Name:     activeProjectCookieName,
			Value:    strconv.FormatInt(projID, 10),
			Path:     cookiePath,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   86400 * 30,
		})

		target := "/"
		if ref := r.Header.Get("Referer"); ref != "" {
			if idx := strings.Index(ref, "://"); idx != -1 {
				rest := ref[idx+3:]
				if slash := strings.Index(rest, "/"); slash != -1 {
					target = rest[slash:]
				}
			}
		}
		if basePath != "" && strings.HasPrefix(target, basePath) {
			target = strings.TrimPrefix(target, basePath)
			if target == "" {
				target = "/"
			}
		}
		// If switching project while on /projects/{id}, navigate to the newly selected project status page.
		if strings.HasPrefix(target, "/projects/") {
			if projID > 0 {
				target = "/projects/" + strconv.FormatInt(projID, 10)
			} else {
				target = "/projects"
			}
		} else if projID > 0 && (strings.HasPrefix(target, "/executions") || strings.HasPrefix(target, "/defects") ||
			strings.HasPrefix(target, "/traceability") || strings.HasPrefix(target, "/releases") || strings.HasPrefix(target, "/reports")) {
			// Strip stale ?project= query param so middleware's newly selected project takes effect.
			if qIdx := strings.Index(target, "?"); qIdx != -1 {
				target = target[:qIdx]
			}
		}

		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)

		next.ServeHTTP(ww, r)

		reqID := middleware.GetReqID(r.Context())
		log.Printf("req_id=%s method=%s path=%s status=%d duration=%s",
			reqID, r.Method, r.URL.Path, ww.Status(), time.Since(start).Round(time.Millisecond))
	})
}
