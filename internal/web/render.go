package web

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"verity-qa/internal/auth"
)

// NavItem represents a single link in the primary sidebar navigation.
type NavItem struct {
	Key        string
	Label      string
	Href       string
	Icon       string
	BadgeCount  int
	AdminOnly   bool
	AdminOrLead bool
}

// Notification represents an item shown in the topbar notification popover.
type Notification struct {
	Title string
	Body  string
	Href  string
	Label string
}

// ShellData holds the shared layout data required by the base application shell.
type ShellData struct {
	PageTitle         string
	BreadcrumbTitle   string
	ActiveNav         string
	NavItems          []NavItem
	GlobalNavItems    []NavItem
	ActiveProjectID   int64
	ActiveProjectCode string
	ActiveProjectName string
	SidebarProjects   []auth.ProjectNavOption
	UserID            int64
	UserName         string
	UserRole         string
	UserRoleLabel    string
	UserInitials     string
	IsAdmin          bool
	CSRFToken        string
	WorkspaceName    string
	WorkspaceBadge   string
	BuildTag         string
	PulseProject     string
	PulseReadiness   int
	PulseHref        string
	Notifications    []Notification
	NotificationText string
}

// ShellDataForUser builds ShellData populated from the authenticated session user.
func ShellDataForUser(pageTitle, breadcrumbTitle, activeNav string, user *auth.SessionUser) ShellData {
	var activeProjID int64
	var activeProjCode, activeProjName string
	var sidebarProjects []auth.ProjectNavOption
	if user != nil {
		activeProjID = user.ActiveProjectID
		activeProjCode = user.ActiveProjectCode
		activeProjName = user.ActiveProjectName
		sidebarProjects = user.Projects
	}

	projSuffix := ""
	if activeProjID > 0 {
		idStr := strconv.FormatInt(activeProjID, 10)
		projSuffix = "?project=" + idStr
	}

	items := []NavItem{
		{Key: "overview", Label: "Overview", Href: "/", Icon: "layout-dashboard"},
		{Key: "executions", Label: "Test executions", Href: "/executions" + projSuffix, Icon: "clipboard-check"},
		{Key: "defects", Label: "Defects", Href: "/defects" + projSuffix, Icon: "alert-triangle"},
		{Key: "traceability", Label: "Traceability", Href: "/traceability" + projSuffix, Icon: "git-branch"},
		{Key: "release", Label: "Release readiness", Href: "/releases" + projSuffix, Icon: "gauge"},
		{Key: "reports", Label: "Reports & exports", Href: "/reports" + projSuffix, Icon: "file-bar-chart-2"},
	}

	globalItems := []NavItem{
		{Key: "projects", Label: "Projects", Href: "/projects", Icon: "folder-kanban"},
		{Key: "library", Label: "Test case library", Href: "/library", Icon: "book-open-check"},
		{Key: "import", Label: "Bulk import", Href: "/import", Icon: "upload", AdminOrLead: true},
		{Key: "users", Label: "Users & access", Href: "/users", Icon: "users", AdminOnly: true},
	}

	var visibleGlobal []NavItem
	isAdmin := user != nil && user.Role == "admin"
	isLeadOrAdmin := user != nil && (user.Role == "admin" || user.Role == "qa_lead")
	for _, item := range globalItems {
		if item.AdminOnly && !isAdmin {
			continue
		}
		if item.AdminOrLead && !isLeadOrAdmin {
			continue
		}
		visibleGlobal = append(visibleGlobal, item)
	}

	userName := "Guest"
	userRole := "viewer"
	userInitials := "G"
	csrfToken := ""
	var userID int64
	if user != nil {
		userID = user.ID
		userName = user.FullName
		userRole = user.Role
		userInitials = user.Initials
		csrfToken = user.CSRFToken
	}

	return ShellData{
		PageTitle:         pageTitle,
		BreadcrumbTitle:   breadcrumbTitle,
		ActiveNav:         activeNav,
		NavItems:          items,
		GlobalNavItems:    visibleGlobal,
		ActiveProjectID:   activeProjID,
		ActiveProjectCode: activeProjCode,
		ActiveProjectName: activeProjName,
		SidebarProjects:   sidebarProjects,
		UserID:            userID,
		UserName:        userName,
		UserRole:        userRole,
		UserRoleLabel:   FormatRole(userRole),
		UserInitials:    userInitials,
		IsAdmin:         isAdmin,
		CSRFToken:       csrfToken,
		WorkspaceName:   "Quality operations",
		WorkspaceBadge:  "QA",
		BuildTag:        "Verity QA",
		PulseProject:    "Release gates",
		PulseReadiness:  0,
		PulseHref:       "/releases",
		Notifications: []Notification{
			{
				Title: "Release readiness",
				Body:  "Review live testing completion and open defect blockers before release.",
				Href:  "/releases",
				Label: "View release readiness",
			},
		},
		NotificationText: "Release readiness",
	}
}

// FormatRole converts a database role identifier into a human-readable label.
func FormatRole(role string) string {
	switch role {
	case "admin":
		return "Administrator"
	case "qa_lead":
		return "QA lead"
	case "qa_engineer":
		return "QA engineer"
	case "project_owner":
		return "Project owner"
	case "developer":
		return "Developer"
	case "viewer":
		return "Viewer"
	default:
		return role
	}
}

// Renderer loads and caches parsed HTML templates per page.
type Renderer struct {
	templates  map[string]*template.Template
	standalone map[string]*template.Template
}

// NewRenderer parses the base layout, all partials, and each page template.
func NewRenderer(templateDir string) (*Renderer, error) {
	layoutFile := filepath.Join(templateDir, "layouts", "app_shell.html")
	partials, err := filepath.Glob(filepath.Join(templateDir, "partials", "*.html"))
	if err != nil {
		return nil, fmt.Errorf("globbing partials: %w", err)
	}

	pages, err := filepath.Glob(filepath.Join(templateDir, "pages", "*.html"))
	if err != nil {
		return nil, fmt.Errorf("globbing pages: %w", err)
	}

	funcs := template.FuncMap{
		"statusClass":   statusBadgeClass,
		"severityClass": severityBadgeClass,
		"avatarClass":   avatarToneClass,
		"metricTone":    metricToneClass,
		"clampPct":      clampPercent,
		"formatRole":    FormatRole,
		"add":           func(a, b int) int { return a + b },
		"sub":           func(a, b int) int { return a - b },
		"deref":         func(p *int64) int64 { if p == nil { return 0 }; return *p },
	}

	parsed := make(map[string]*template.Template, len(pages))
	standalone := make(map[string]*template.Template)
	for _, page := range pages {
		name := filepath.Base(page)
		if name == "login.html" {
			files := append([]string{page}, partials...)
			tmpl, err := template.New(name).Funcs(funcs).ParseFiles(files...)
			if err != nil {
				return nil, fmt.Errorf("parsing standalone template %s: %w", page, err)
			}
			standalone[name] = tmpl
			continue
		}

		files := make([]string, 0, 2+len(partials))
		files = append(files, layoutFile)
		files = append(files, partials...)
		files = append(files, page)

		tmpl, err := template.New(filepath.Base(layoutFile)).Funcs(funcs).ParseFiles(files...)
		if err != nil {
			return nil, fmt.Errorf("parsing template %s: %w", page, err)
		}
		parsed[name] = tmpl
	}

	return &Renderer{templates: parsed, standalone: standalone}, nil
}

// Render writes either the full application shell or the HTMX content fragment with status 200.
func (r *Renderer) Render(w http.ResponseWriter, req *http.Request, page string, data any) {
	r.RenderStatus(w, req, http.StatusOK, page, data)
}

// RenderStatus writes either the full application shell or the HTMX content fragment with a custom status.
func (r *Renderer) RenderStatus(w http.ResponseWriter, req *http.Request, status int, page string, data any) {
	tmpl, ok := r.templates[page]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}

	block := "app_shell"
	if IsHTMX(req) && req.Header.Get("HX-Target") == "main-content" {
		block = "content"
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, block, data); err != nil {
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// RenderBlock renders a named template block (e.g. a table partial) for HTMX swaps.
func (r *Renderer) RenderBlock(w http.ResponseWriter, status int, page, block string, data any) {
	tmpl, ok := r.templates[page]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, block, data); err != nil {
		http.Error(w, "failed to render block", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// RenderStandaloneStatus renders a standalone template without the app shell.
func (r *Renderer) RenderStandaloneStatus(w http.ResponseWriter, status int, page string, data any) {
	tmpl, ok := r.standalone[page]
	if !ok {
		http.Error(w, "standalone template not found", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, page, data); err != nil {
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// IsHTMX reports whether the incoming request was triggered by HTMX.
func IsHTMX(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-Request"), "true")
}

func statusBadgeClass(status string) string {
	switch status {
	case "Passed", "Approved", "Closed", "Active", "Resolved", "Ready", "Completed":
		return "v-badge-pass"
	case "Failed", "Open", "Reopened":
		return "v-badge-fail"
	case "Blocked", "At risk", "Paused":
		return "v-badge-blocked"
	case "In progress", "Ready to retest", "In review":
		return "v-badge-progress"
	case "Not applicable":
		return "v-badge-na"
	case "Not run", "Not started", "Draft", "On hold", "Archived", "Inactive", "Deprecated":
		return "v-badge-neutral"
	default:
		return "v-badge-neutral"
	}
}

func severityBadgeClass(severity string) string {
	switch severity {
	case "Critical":
		return "v-sev-critical"
	case "High":
		return "v-sev-high"
	case "Medium":
		return "v-sev-medium"
	default:
		return "v-sev-low"
	}
}

func avatarToneClass(tone string) string {
	switch tone {
	case "violet":
		return "v-avatar-violet"
	case "blue":
		return "v-avatar-blue"
	case "green":
		return "v-avatar-green"
	case "amber":
		return "v-avatar-amber"
	case "rose", "red":
		return "v-avatar-rose"
	case "cyan":
		return "v-avatar-cyan"
	default:
		return "v-avatar-indigo"
	}
}

func metricToneClass(tone string) string {
	switch tone {
	case "pass":
		return "v-tone-pass"
	case "fail":
		return "v-tone-fail"
	case "progress":
		return "v-tone-progress"
	case "blocked":
		return "v-tone-blocked"
	default:
		return "v-tone-neutral"
	}
}

func clampPercent(value int) int {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}
