package defects

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"verity-qa/internal/auth"
	"verity-qa/internal/comments"
	"verity-qa/internal/executions"
	"verity-qa/internal/library"
	"verity-qa/internal/projects"
	"verity-qa/internal/users"
	"verity-qa/internal/web"
)

// ListPageData is the view model for defects.html.
type ListPageData struct {
	Shell      web.ShellData
	Defects    []Defect
	Projects   []projects.Project
	AllUsers   []users.User
	TestCases  []library.TestCase
	Categories []library.Category
	FailedRuns []FailedExecutionOption
	Severities []string
	Priorities []string
	Statuses   []string
	Filter     ListFilter
	CanCreate  bool
	Notice     string
	Error      string
}

// DetailPageData is the view model for defect_detail.html.
type DetailPageData struct {
	Shell        web.ShellData
	Defect       Defect
	Evidence     []executions.EvidenceItem
	AuditLogs    []AuditEntry
	AllUsers     []users.User
	Severities   []string
	Priorities   []string
	Statuses     []string
	StepsText    string
	UserRole     string
	CanEdit      bool
	Comments     []comments.Comment
	MentionUsers []comments.MentionUser
	CanComment   bool
	Notice       string
	Error        string
}

// Handler serves Defect Management endpoints.
type Handler struct {
	repo         Repository
	projectRepo  projects.Repository
	userRepo     users.Repository
	libraryRepo  library.Repository
	storage      *executions.LocalEvidenceStorage
	commentsRepo comments.Repository
	renderer     *web.Renderer
}

// NewHandler creates a defects Handler.
func NewHandler(
	repo Repository,
	projectRepo projects.Repository,
	userRepo users.Repository,
	libraryRepo library.Repository,
	storage *executions.LocalEvidenceStorage,
	commentsRepo comments.Repository,
	renderer *web.Renderer,
) *Handler {
	return &Handler{
		repo:         repo,
		projectRepo:  projectRepo,
		userRepo:     userRepo,
		libraryRepo:  libraryRepo,
		storage:      storage,
		commentsRepo: commentsRepo,
		renderer:     renderer,
	}
}

// ListDefects handles GET /defects.
func (h *Handler) ListDefects(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	filter := parseFilter(r)

	data, err := h.buildListData(r, actor, filter, "", "")
	if err != nil {
		data.Error = "Unable to load defects."
		h.renderListOrTable(w, r, http.StatusInternalServerError, data)
		return
	}
	h.renderListOrTable(w, r, http.StatusOK, data)
}

// CreateDefect handles POST /defects.
func (h *Handler) CreateDefect(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())

	r.Body = http.MaxBytesReader(w, r.Body, executions.MaxEvidenceBytes+1024*512)
	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(executions.MaxEvidenceBytes); err != nil {
			h.renderListError(w, r, actor, http.StatusBadRequest, "Upload failed: file exceeds 10 MB or form is invalid.")
			return
		}
	} else {
		if err := r.ParseForm(); err != nil {
			h.renderListError(w, r, actor, http.StatusBadRequest, "Invalid form submission.")
			return
		}
	}

	projID, _ := strconv.ParseInt(r.FormValue("project_id"), 10, 64)
	var execPtr, tcPtr, assigneePtr *int64
	if eid, err := strconv.ParseInt(r.FormValue("test_execution_id"), 10, 64); err == nil && eid > 0 {
		execPtr = &eid
	}
	var tcIDs []int64
	seenTC := make(map[int64]bool)
	for _, raw := range r.Form["test_case_ids"] {
		if tcid, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && tcid > 0 && !seenTC[tcid] {
			seenTC[tcid] = true
			tcIDs = append(tcIDs, tcid)
		}
	}
	if tcid, err := strconv.ParseInt(r.FormValue("test_case_id"), 10, 64); err == nil && tcid > 0 && !seenTC[tcid] {
		seenTC[tcid] = true
		tcIDs = append(tcIDs, tcid)
	}
	if len(tcIDs) > 0 {
		first := tcIDs[0]
		tcPtr = &first
	}
	if aid, err := strconv.ParseInt(r.FormValue("assignee_id"), 10, 64); err == nil && aid > 0 {
		assigneePtr = &aid
	}

	input := CreateInput{
		ProjectID:         projID,
		TestExecutionID:   execPtr,
		TestCaseID:        tcPtr,
		TestCaseIDs:       tcIDs,
		Title:             strings.TrimSpace(r.FormValue("title")),
		Description:       strings.TrimSpace(r.FormValue("description")),
		ExpectedBehavior:  strings.TrimSpace(r.FormValue("expected_behavior")),
		ActualBehavior:    strings.TrimSpace(r.FormValue("actual_behavior")),
		ReproductionSteps: ParseSteps(r.FormValue("reproduction_steps")),
		Severity:          strings.TrimSpace(r.FormValue("severity")),
		Priority:          strings.TrimSpace(r.FormValue("priority")),
		Status:            strings.TrimSpace(r.FormValue("status")),
		AssigneeID:        assigneePtr,
	}

	if input.ProjectID <= 0 || input.Title == "" {
		h.renderListError(w, r, actor, http.StatusUnprocessableEntity, "Project and defect title are required.")
		return
	}

	// A test case is optional; create one in the library only when requested.
	if input.TestCaseID == nil {
		newTCTitle := strings.TrimSpace(r.FormValue("new_test_case_title"))
		if newTCTitle != "" && h.libraryRepo != nil {
			catID, _ := strconv.ParseInt(r.FormValue("new_test_case_category_id"), 10, 64)
			if catID <= 0 {
				if cats, catErr := h.libraryRepo.ListCategories(r.Context()); catErr == nil && len(cats) > 0 {
					catID = cats[0].ID
				}
			}
			tcPriority := strings.TrimSpace(r.FormValue("new_test_case_priority"))
			if tcPriority == "" {
				tcPriority = "Medium"
			}
			steps := input.ReproductionSteps
			if len(steps) == 0 {
				steps = []string{"Reproduce: " + input.Title}
			}
			exp := input.ExpectedBehavior
			if exp == "" {
				exp = "System behaves as expected without defect."
			}
			var tcProjPtr *int64
			scope := strings.TrimSpace(r.FormValue("new_test_case_scope"))
			if scope == "private" {
				tcProjPtr = &input.ProjectID
			} else if scope == "" && h.projectRepo != nil {
				if proj, _, _, _, pErr := h.projectRepo.GetDetail(r.Context(), input.ProjectID, actor); pErr == nil && proj.TestCasesVisibility == "private" {
					tcProjPtr = &input.ProjectID
				}
			}
			createdTC, tcErr := h.libraryRepo.Create(r.Context(), library.CreateInput{
				ProjectID:       tcProjPtr,
				OriginProjectID: &input.ProjectID,
				Title:           newTCTitle,
				Description:     "Created from defect: " + input.Title,
				CategoryID:      catID,
				Priority:        tcPriority,
				Status:          "Draft",
				Steps:           steps,
				ExpectedResult:  exp,
			}, actor)
			if tcErr != nil {
				status := http.StatusUnprocessableEntity
				if errors.Is(tcErr, library.ErrForbidden) {
					status = http.StatusForbidden
				}
				h.renderListError(w, r, actor, status, "Unable to create test case in library: "+tcErr.Error())
				return
			}
			if tcProjPtr == nil && h.projectRepo != nil {
				_, _ = h.projectRepo.AddTestCases(r.Context(), input.ProjectID, []int64{createdTC.ID}, actor)
			}
			input.TestCaseID = &createdTC.ID
		}
	}

	var evInput *executions.NewEvidenceInput
	if strings.HasPrefix(contentType, "multipart/form-data") && h.storage != nil {
		if file, header, err := r.FormFile("evidence"); err == nil {
			defer file.Close()
			key, safeName, mime, size, saveErr := h.storage.Save(header.Filename, file)
			if saveErr != nil {
				h.renderListError(w, r, actor, http.StatusUnprocessableEntity, saveErr.Error())
				return
			}
			evInput = &executions.NewEvidenceInput{
				FileName:      safeName,
				ContentType:   mime,
				FileSizeBytes: size,
				StorageKey:    key,
			}
		}
	}

	created, err := h.repo.Create(r.Context(), input, evInput, actor)
	if err != nil {
		if evInput != nil && h.storage != nil {
			h.storage.Delete(evInput.StorageKey)
		}
		status := http.StatusInternalServerError
		if errors.Is(err, ErrForbidden) {
			status = http.StatusForbidden
		} else if errors.Is(err, ErrInvalidSeverity) || errors.Is(err, ErrInvalidPriority) || errors.Is(err, ErrInvalidStatus) {
			status = http.StatusUnprocessableEntity
		}
		h.renderListError(w, r, actor, status, err.Error())
		return
	}

	data, _ := h.buildListData(r, actor, ListFilter{}, "Reported "+created.Code+" · "+created.Title+".", "")
	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderer.RenderBlock(w, http.StatusOK, "defects.html", "defects_content", data)
		return
	}
	http.Redirect(w, r, "/defects/"+strconv.FormatInt(created.ID, 10), http.StatusSeeOther)
}

// ShowDefect handles GET /defects/{id}.
func (h *Handler) ShowDefect(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	h.renderDetail(w, r, actor, id, "", "")
}

// AddComment handles POST /defects/{id}/comments.
func (h *Handler) AddComment(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if actor == nil || actor.Role == "viewer" {
		http.Error(w, comments.ErrForbidden.Error(), http.StatusForbidden)
		return
	}
	if h.commentsRepo == nil {
		http.Error(w, "Discussion is unavailable.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderDetail(w, r, actor, id, "", "Invalid form submission.")
		return
	}
	body := strings.TrimSpace(r.FormValue("body"))
	if body == "" || utf8.RuneCountInString(body) > comments.MaxCommentLength {
		h.renderDetail(w, r, actor, id, "", "Comments must contain 1 to 5000 characters.")
		return
	}
	mentionIDs, err := comments.ParseMentionIDs(r.FormValue("mention_ids"))
	if err != nil {
		h.renderDetail(w, r, actor, id, "", "Select valid project users to mention.")
		return
	}
	if err := h.commentsRepo.AddDefect(r.Context(), id, body, mentionIDs, actor); err != nil {
		switch {
		case errors.Is(err, comments.ErrForbidden):
			http.Error(w, err.Error(), http.StatusForbidden)
		case errors.Is(err, comments.ErrTargetNotFound):
			http.NotFound(w, r)
		case errors.Is(err, comments.ErrInvalidMentions):
			h.renderDetail(w, r, actor, id, "", "Select valid project users to mention.")
		default:
			http.Error(w, "Unable to add defect comment.", http.StatusInternalServerError)
		}
		return
	}
	if web.IsHTMX(r) {
		h.renderDetail(w, r, actor, id, "Comment added.", "")
		return
	}
	http.Redirect(w, r, "/defects/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// UpdateDefect handles POST /defects/{id}/update.
func (h *Handler) UpdateDefect(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderDetail(w, r, actor, id, "", "Invalid form submission.")
		return
	}

	var assigneePtr *int64
	if aid, err := strconv.ParseInt(r.FormValue("assignee_id"), 10, 64); err == nil && aid > 0 {
		assigneePtr = &aid
	}

	input := UpdateInput{
		Title:             strings.TrimSpace(r.FormValue("title")),
		Description:       strings.TrimSpace(r.FormValue("description")),
		ExpectedBehavior:  strings.TrimSpace(r.FormValue("expected_behavior")),
		ActualBehavior:    strings.TrimSpace(r.FormValue("actual_behavior")),
		ReproductionSteps: ParseSteps(r.FormValue("reproduction_steps")),
		Severity:          strings.TrimSpace(r.FormValue("severity")),
		Priority:          strings.TrimSpace(r.FormValue("priority")),
		Status:            strings.TrimSpace(r.FormValue("status")),
		AssigneeID:        assigneePtr,
	}
	if input.Title == "" {
		h.renderDetail(w, r, actor, id, "", "Defect title is required.")
		return
	}

	updated, err := h.repo.Update(r.Context(), id, input, actor)
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrDefectNotFound) {
			http.NotFound(w, r)
			return
		}
		h.renderDetail(w, r, actor, id, "", err.Error())
		return
	}

	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderDetail(w, r, actor, id, "Updated "+updated.Code+" ("+updated.Status+").", "")
		return
	}
	http.Redirect(w, r, "/defects/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// AddEvidence handles POST /defects/{id}/evidence.
func (h *Handler) AddEvidence(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, executions.MaxEvidenceBytes*3+1024*512)
	if err := r.ParseMultipartForm(executions.MaxEvidenceBytes); err != nil {
		h.renderDetail(w, r, actor, id, "", "Upload failed: file exceeds 50 MB limit or form is invalid.")
		return
	}
	if h.storage == nil {
		h.renderDetail(w, r, actor, id, "", "Evidence storage is not configured.")
		return
	}

	headers := r.MultipartForm.File["evidence"]
	if len(headers) == 0 {
		h.renderDetail(w, r, actor, id, "", "Please select one or more files to upload.")
		return
	}

	var uploadedNames []string
	for _, header := range headers {
		file, openErr := header.Open()
		if openErr != nil {
			h.renderDetail(w, r, actor, id, "", "Unable to read uploaded file.")
			return
		}
		key, safeName, mime, size, saveErr := h.storage.Save(header.Filename, file)
		_ = file.Close()
		if saveErr != nil {
			h.renderDetail(w, r, actor, id, "", saveErr.Error())
			return
		}

		ev := executions.NewEvidenceInput{
			FileName:      safeName,
			ContentType:   mime,
			FileSizeBytes: size,
			StorageKey:    key,
		}
		if err := h.repo.AddEvidence(r.Context(), id, ev, actor); err != nil {
			h.storage.Delete(key)
			if errors.Is(err, ErrForbidden) {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			h.renderDetail(w, r, actor, id, "", err.Error())
			return
		}
		uploadedNames = append(uploadedNames, safeName)
	}

	if web.IsHTMX(r) {
		h.renderDetail(w, r, actor, id, "Attached "+strings.Join(uploadedNames, ", ")+".", "")
		return
	}
	http.Redirect(w, r, "/defects/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// DownloadEvidence handles GET /defects/evidence/{evidenceID}.
func (h *Handler) DownloadEvidence(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	evID, err := strconv.ParseInt(chi.URLParam(r, "evidenceID"), 10, 64)
	if err != nil || evID <= 0 {
		http.NotFound(w, r)
		return
	}

	ev, err := h.repo.GetEvidenceForDownload(r.Context(), evID, actor)
	if err != nil {
		if errors.Is(err, ErrEvidenceNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "Unable to retrieve evidence.", http.StatusInternalServerError)
		return
	}

	if h.storage == nil {
		http.NotFound(w, r)
		return
	}
	fullPath, err := h.storage.ResolvePath(ev.StorageKey)
	if err != nil {
		http.Error(w, "Invalid evidence path.", http.StatusBadRequest)
		return
	}
	if _, err := os.Stat(fullPath); err != nil {
		http.NotFound(w, r)
		return
	}

	disp := "attachment"
	if r.URL.Query().Get("inline") == "1" {
		disp = "inline"
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disp, ev.FileName))
	if ev.ContentType != "" {
		w.Header().Set("Content-Type", ev.ContentType)
	}
	http.ServeFile(w, r, fullPath)
}

func (h *Handler) buildListData(r *http.Request, actor *auth.SessionUser, filter ListFilter, notice, errMsg string) (ListPageData, error) {
	list, err := h.repo.List(r.Context(), actor, filter)
	if err != nil {
		return ListPageData{}, err
	}
	projs, _ := h.projectRepo.List(r.Context(), actor, "", "", "name")
	allUsers, _ := h.userRepo.ListActive(r.Context())
	var tcs []library.TestCase
	var cats []library.Category
	if h.libraryRepo != nil {
		var visUID int64
		var visAdmin bool
		if actor != nil {
			visUID = actor.ID
			visAdmin = actor.Role == "admin"
		}
		res, _ := h.libraryRepo.List(r.Context(), library.ListFilter{
			Page:            1,
			PageSize:        100,
			SortBy:          "name",
			VisibleToUserID: visUID,
			VisibleIsAdmin:  visAdmin,
		})
		tcs = res.Items
		cats, _ = h.libraryRepo.ListCategories(r.Context())
	}
	failedRuns, _ := h.repo.ListFailedExecutions(r.Context(), actor)

	canCreate := actor != nil && actor.Role != "viewer" && (actor.Role == "admin" || len(projs) > 0)
	return ListPageData{
		Shell:      web.ShellDataForUser("Defects | Verity QA", "Defects", "defects", actor),
		Defects:    list,
		Projects:   projs,
		AllUsers:   allUsers,
		TestCases:  tcs,
		Categories: cats,
		FailedRuns: failedRuns,
		Severities: ValidSeverities,
		Priorities: ValidPriorities,
		Statuses:   ValidStatuses,
		Filter:     filter,
		CanCreate:  canCreate,
		Notice:     notice,
		Error:      errMsg,
	}, nil
}

// SearchTestCases handles GET /defects/test-cases/search and returns matching <select> options for HTMX.
func (h *Handler) SearchTestCases(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	projID, _ := strconv.ParseInt(r.URL.Query().Get("project_id"), 10, 64)

	var tcs []library.TestCase
	if h.libraryRepo != nil {
		var visUID int64
		var visAdmin bool
		if actor != nil {
			visUID = actor.ID
			visAdmin = actor.Role == "admin"
		}
		res, _ := h.libraryRepo.List(r.Context(), library.ListFilter{
			Query:           q,
			ProjectID:       projID,
			VisibleToUserID: visUID,
			VisibleIsAdmin:  visAdmin,
			Page:            1,
			PageSize:        100,
			SortBy:          "name",
		})
		tcs = res.Items
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	if len(tcs) == 0 {
		b.WriteString(`<div class="px-2 py-2 text-center" style="font-size:11px;color:var(--muted-foreground);">No matching test cases found.</div>`)
	}
	for _, tc := range tcs {
		b.WriteString(`<label class="d-flex align-items-center gap-2 px-2 py-1 border-bottom" style="font-size:11px;cursor:pointer;">` +
			`<input type="checkbox" name="test_case_ids" value="` + strconv.FormatInt(tc.ID, 10) + `" />` +
			`<span class="text-truncate"><strong class="fw-semibold">` + htmlEscape(tc.Code) + `</strong> · ` + htmlEscape(tc.Title) + `</span></label>`)
	}
	_, _ = w.Write([]byte(b.String()))
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")
	return r.Replace(s)
}

func (h *Handler) renderDetail(w http.ResponseWriter, r *http.Request, actor *auth.SessionUser, id int64, notice, errMsg string) {
	d, evs, logs, role, err := h.repo.GetDetail(r.Context(), id, actor)
	if err != nil {
		if errors.Is(err, ErrDefectNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "Failed to load defect.", http.StatusInternalServerError)
		return
	}

	var discussion []comments.Comment
	var mentionUsers []comments.MentionUser
	if h.commentsRepo != nil {
		discussion, err = h.commentsRepo.ListDefect(r.Context(), id, actor)
		if err != nil {
			if errors.Is(err, comments.ErrForbidden) {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			if errors.Is(err, comments.ErrTargetNotFound) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "Failed to load defect discussion.", http.StatusInternalServerError)
			return
		}
		mentionUsers, err = h.commentsRepo.MentionUsersForDefect(r.Context(), id, actor)
		if err != nil {
			if errors.Is(err, comments.ErrForbidden) {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			if errors.Is(err, comments.ErrTargetNotFound) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "Failed to load discussion mention users.", http.StatusInternalServerError)
			return
		}
	}
	allUsers, _ := h.userRepo.ListActive(r.Context())
	data := DetailPageData{
		Shell:        web.ShellDataForUser(d.Code+" | Verity QA", d.Code, "defects", actor),
		Defect:       d,
		Evidence:     evs,
		AuditLogs:    logs,
		AllUsers:     allUsers,
		Severities:   ValidSeverities,
		Priorities:   ValidPriorities,
		Statuses:     ValidStatuses,
		StepsText:    strings.Join(d.ReproductionSteps, "\n"),
		UserRole:     role,
		CanEdit:      CanEditDefect(actor, role),
		Comments:     discussion,
		MentionUsers: mentionUsers,
		CanComment:   h.commentsRepo != nil && comments.CanComment(actor, role),
		Notice:       notice,
		Error:        errMsg,
	}

	if web.IsHTMX(r) && r.Header.Get("HX-Target") == "defect-detail-content" {
		h.renderer.RenderBlock(w, http.StatusOK, "defect_detail.html", "defect_detail_content", data)
		return
	}
	h.renderer.RenderStatus(w, r, http.StatusOK, "defect_detail.html", data)
}

func (h *Handler) renderListOrTable(w http.ResponseWriter, r *http.Request, status int, data ListPageData) {
	if web.IsHTMX(r) && r.Header.Get("HX-Target") == "defects-table" {
		h.renderer.RenderBlock(w, status, "defects.html", "defects_table", data)
		return
	}
	h.renderer.RenderStatus(w, r, status, "defects.html", data)
}

func (h *Handler) renderListError(w http.ResponseWriter, r *http.Request, actor *auth.SessionUser, status int, msg string) {
	data, _ := h.buildListData(r, actor, ListFilter{}, "", msg)
	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderer.RenderBlock(w, status, "defects.html", "defects_content", data)
		return
	}
	h.renderer.RenderStatus(w, r, status, "defects.html", data)
}

func parseFilter(r *http.Request) ListFilter {
	projID, _ := strconv.ParseInt(r.URL.Query().Get("project"), 10, 64)
	if !r.URL.Query().Has("project") {
		if actor, ok := auth.UserFromContext(r.Context()); ok && actor.ActiveProjectID > 0 {
			projID = actor.ActiveProjectID
		}
	}
	assigneeID, _ := strconv.ParseInt(r.URL.Query().Get("assignee"), 10, 64)
	return ListFilter{
		Query:      strings.TrimSpace(r.URL.Query().Get("q")),
		ProjectID:  projID,
		Severity:   strings.TrimSpace(r.URL.Query().Get("severity")),
		Status:     strings.TrimSpace(r.URL.Query().Get("status")),
		AssigneeID: assigneeID,
		SortBy:     strings.TrimSpace(r.URL.Query().Get("sort")),
	}
}
