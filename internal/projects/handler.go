package projects

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"verity-qa/internal/auth"
	"verity-qa/internal/library"
	"verity-qa/internal/overview"
	"verity-qa/internal/users"
	"verity-qa/internal/web"
)

// ListPageData is the view model for projects.html.
type ListPageData struct {
	Shell      web.ShellData
	Projects   []Project
	AllUsers   []users.User
	Statuses   []string
	Query      string
	Status     string
	SortBy     string
	CanCreate  bool
	Notice     string
	Error      string
}

// DetailPageData is the view model for project_detail.html.
type DetailPageData struct {
	Shell        web.ShellData
	Project      Project
	Stats        ProjectStats
	Overview     *overview.DashboardStats
	Instances    []ProjectInstanceSummary
	Members      []Member
	TestCases    []ProjectTestCase
	AssignedMap  map[int64]bool
	LibraryCases []library.TestCase
	Categories   []library.Category
	AuditLogs    []AuditEntry
	AllUsers     []users.User
	Statuses     []string
	ProjectRoles []string
	UserRole     string
	CanManage    bool
	Notice       string
	Error        string
}

// Handler serves project portfolio and workspace management endpoints.
type Handler struct {
	repo         Repository
	userRepo     users.Repository
	libraryRepo  library.Repository
	overviewRepo overview.Repository
	renderer     *web.Renderer
}

// NewHandler creates a projects Handler.
func NewHandler(repo Repository, userRepo users.Repository, libraryRepo library.Repository, overviewRepo overview.Repository, renderer *web.Renderer) *Handler {
	return &Handler{repo: repo, userRepo: userRepo, libraryRepo: libraryRepo, overviewRepo: overviewRepo, renderer: renderer}
}

// ShowProjectForID renders a project's unified overview & status page with the specified active sidebar nav key.
func (h *Handler) ShowProjectForID(w http.ResponseWriter, r *http.Request, projectID int64, activeNav string) {
	actor, _ := auth.UserFromContext(r.Context())
	h.renderDetailWithNav(w, r, actor, projectID, activeNav, "", "")
}

// ListProjects handles GET /projects.
func (h *Handler) ListProjects(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))

	list, err := h.repo.List(r.Context(), actor, query, status, sortBy)
	allUsers, _ := h.userRepo.ListActive(r.Context())

	data := ListPageData{
		Shell:     web.ShellDataForUser("Projects | Verity QA", "Projects", "projects", actor),
		Projects:  list,
		AllUsers:  allUsers,
		Statuses:  ValidStatuses,
		Query:     query,
		Status:    status,
		SortBy:    sortBy,
		CanCreate: CanCreateProject(actor),
	}
	if err != nil {
		data.Error = "Unable to load projects from database."
		h.renderListOrTable(w, r, http.StatusInternalServerError, data)
		return
	}

	h.renderListOrTable(w, r, http.StatusOK, data)
}

// CreateProject handles POST /projects.
func (h *Handler) CreateProject(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	if !CanCreateProject(actor) {
		h.renderListError(w, r, actor, http.StatusForbidden, "Only administrators and QA leads can create projects.")
		return
	}

	if err := r.ParseForm(); err != nil {
		h.renderListError(w, r, actor, http.StatusBadRequest, "Invalid form submission.")
		return
	}

	ownerID, _ := strconv.ParseInt(r.FormValue("owner_id"), 10, 64)
	input := CreateInput{
		Code:                strings.TrimSpace(r.FormValue("code")),
		Name:                strings.TrimSpace(r.FormValue("name")),
		Description:         strings.TrimSpace(r.FormValue("description")),
		OwnerID:             ownerID,
		Status:              strings.TrimSpace(r.FormValue("status")),
		TestCasesVisibility: strings.TrimSpace(r.FormValue("test_cases_visibility")),
	}
	if input.Name == "" {
		h.renderListError(w, r, actor, http.StatusUnprocessableEntity, "Project name is required.")
		return
	}

	created, err := h.repo.Create(r.Context(), input, actor)
	if err != nil {
		status := http.StatusInternalServerError
		msg := "Failed to create project."
		if errors.Is(err, ErrDuplicateCode) || errors.Is(err, ErrInvalidStatus) {
			status = http.StatusUnprocessableEntity
			msg = err.Error()
		} else if errors.Is(err, ErrForbidden) {
			status = http.StatusForbidden
			msg = err.Error()
		}
		h.renderListError(w, r, actor, status, msg)
		return
	}

	list, _ := h.repo.List(r.Context(), actor, "", "", "")
	allUsers, _ := h.userRepo.ListActive(r.Context())
	data := ListPageData{
		Shell:     web.ShellDataForUser("Projects | Verity QA", "Projects", "projects", actor),
		Projects:  list,
		AllUsers:  allUsers,
		Statuses:  ValidStatuses,
		CanCreate: CanCreateProject(actor),
		Notice:    created.Name + " (" + created.Code + ") created.",
	}
	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderer.RenderBlock(w, http.StatusOK, "projects.html", "projects_content", data)
		return
	}
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

// ShowProject handles GET /projects/{id}.
func (h *Handler) ShowProject(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}

	h.renderDetail(w, r, actor, projectID, "", "")
}

// UpdateProject handles POST /projects/{id}/update.
func (h *Handler) UpdateProject(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}

	if err := r.ParseForm(); err != nil {
		h.renderDetail(w, r, actor, projectID, "", "Invalid form submission.")
		return
	}

	ownerID, _ := strconv.ParseInt(r.FormValue("owner_id"), 10, 64)
	input := UpdateInput{
		Name:                strings.TrimSpace(r.FormValue("name")),
		Description:         strings.TrimSpace(r.FormValue("description")),
		OwnerID:             ownerID,
		Status:              strings.TrimSpace(r.FormValue("status")),
		TestCasesVisibility: strings.TrimSpace(r.FormValue("test_cases_visibility")),
	}
	if input.Name == "" || input.OwnerID <= 0 {
		h.renderDetail(w, r, actor, projectID, "", "Project name and owner are required.")
		return
	}

	if _, err := h.repo.Update(r.Context(), projectID, input, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrProjectNotFound) {
			http.NotFound(w, r)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", err.Error())
		return
	}

	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderDetail(w, r, actor, projectID, "Project details updated.", "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// ArchiveProject handles POST /projects/{id}/archive.
func (h *Handler) ArchiveProject(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}

	if _, err := h.repo.Archive(r.Context(), projectID, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrProjectNotFound) {
			http.NotFound(w, r)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", "Failed to archive project.")
		return
	}

	if web.IsHTMX(r) {
		h.renderDetail(w, r, actor, projectID, "Project archived.", "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// RestoreProject handles POST /projects/{id}/restore.
func (h *Handler) RestoreProject(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}

	if _, err := h.repo.Restore(r.Context(), projectID, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrProjectNotFound) {
			http.NotFound(w, r)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", "Failed to restore project.")
		return
	}

	if web.IsHTMX(r) {
		h.renderDetail(w, r, actor, projectID, "Project restored to Active.", "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// DeleteProject handles POST /projects/{id}/delete.
func (h *Handler) DeleteProject(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}

	if err := h.repo.Delete(r.Context(), projectID, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if errors.Is(err, ErrProjectNotFound) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Failed to delete project.", http.StatusInternalServerError)
		return
	}

	if web.IsHTMX(r) {
		w.Header().Set("HX-Redirect", "/projects")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/projects", http.StatusSeeOther)
}

// UpsertMember handles POST /projects/{id}/members.
func (h *Handler) UpsertMember(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderDetail(w, r, actor, projectID, "", "Invalid form submission.")
		return
	}

	userID, _ := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	projectRole := strings.TrimSpace(r.FormValue("project_role"))
	if userID <= 0 || !IsValidProjectRole(projectRole) {
		h.renderDetail(w, r, actor, projectID, "", "Please choose a valid user and project role.")
		return
	}

	if err := h.repo.UpsertMember(r.Context(), projectID, userID, projectRole, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", err.Error())
		return
	}

	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderDetail(w, r, actor, projectID, "Project member role saved.", "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// RemoveMember handles POST /projects/{id}/members/{userID}/remove.
func (h *Handler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}
	userID, err := strconv.ParseInt(chi.URLParam(r, "userID"), 10, 64)
	if err != nil || userID <= 0 {
		h.renderDetail(w, r, actor, projectID, "", "Invalid member ID.")
		return
	}

	if err := h.repo.RemoveMember(r.Context(), projectID, userID, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", err.Error())
		return
	}

	if web.IsHTMX(r) {
		h.renderDetail(w, r, actor, projectID, "Member removed from project.", "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// AddTestCases handles POST /projects/{id}/test-cases.
func (h *Handler) AddTestCases(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}
	_ = r.ParseForm()

	var ids []int64
	for _, s := range r.Form["test_case_ids"] {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 {
			ids = append(ids, v)
		}
	}
	if len(ids) == 0 {
		h.renderDetail(w, r, actor, projectID, "", "Select at least one test case to add to the project.")
		return
	}

	added, err := h.repo.AddTestCases(r.Context(), projectID, ids, actor)
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", err.Error())
		return
	}

	msg := "Added " + strconv.Itoa(added) + " test case(s) to the project suite."
	if added == 0 {
		msg = "Selected test cases are already in this project."
	}
	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderDetail(w, r, actor, projectID, msg, "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// RemoveTestCase handles POST /projects/{id}/test-cases/{tcID}/remove.
func (h *Handler) RemoveTestCase(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	tcID, tcErr := strconv.ParseInt(chi.URLParam(r, "tcID"), 10, 64)
	if err != nil || tcErr != nil || projectID <= 0 || tcID <= 0 {
		http.NotFound(w, r)
		return
	}

	if err := h.repo.RemoveTestCase(r.Context(), projectID, tcID, actor); err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		h.renderDetail(w, r, actor, projectID, "", err.Error())
		return
	}

	if web.IsHTMX(r) {
		h.renderDetail(w, r, actor, projectID, "Test case removed from project suite.", "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

// CreateTestCase handles POST /projects/{id}/test-cases/create, creating a test case
// using the project's test_cases_visibility (public -> global library + project; private -> project-only).
func (h *Handler) CreateTestCase(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || projectID <= 0 {
		http.NotFound(w, r)
		return
	}
	proj, _, _, role, err := h.repo.GetDetail(r.Context(), projectID, actor)
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !CanManageProject(actor, role) || h.libraryRepo == nil {
		http.Error(w, ErrForbidden.Error(), http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderDetail(w, r, actor, projectID, "", "Invalid form submission.")
		return
	}

	catID, _ := strconv.ParseInt(r.FormValue("category_id"), 10, 64)
	steps := library.ParseSteps(r.FormValue("steps"))
	title := strings.TrimSpace(r.FormValue("title"))
	expected := strings.TrimSpace(r.FormValue("expected_result"))
	if title == "" || catID <= 0 || len(steps) == 0 || expected == "" {
		h.renderDetail(w, r, actor, projectID, "", "Title, category, steps, and expected result are required.")
		return
	}

	var projPtr *int64
	if proj.TestCasesVisibility == "private" {
		projPtr = &projectID
	}

	created, err := h.libraryRepo.Create(r.Context(), library.CreateInput{
		Code:            strings.TrimSpace(r.FormValue("code")),
		ProjectID:       projPtr,
		OriginProjectID: &projectID,
		Title:           title,
		Description:    strings.TrimSpace(r.FormValue("description")),
		CategoryID:     catID,
		Module:         strings.TrimSpace(r.FormValue("module")),
		Priority:       strings.TrimSpace(r.FormValue("priority")),
		Status:         strings.TrimSpace(r.FormValue("status")),
		Preconditions:  strings.TrimSpace(r.FormValue("preconditions")),
		TestInputs:     strings.TrimSpace(r.FormValue("test_inputs")),
		Steps:          steps,
		ExpectedResult: expected,
	}, actor)
	if err != nil {
		h.renderDetail(w, r, actor, projectID, "", err.Error())
		return
	}

	if projPtr == nil {
		_, _ = h.repo.AddTestCases(r.Context(), projectID, []int64{created.ID}, actor)
	}

	notice := fmt.Sprintf("Created %s (%s) and added to project.", created.Code, proj.TestCasesVisibility)
	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderDetail(w, r, actor, projectID, notice, "")
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(projectID, 10), http.StatusSeeOther)
}

func (h *Handler) renderDetail(w http.ResponseWriter, r *http.Request, actor *auth.SessionUser, projectID int64, notice, errMsg string) {
	h.renderDetailWithNav(w, r, actor, projectID, "projects", notice, errMsg)
}

func (h *Handler) renderDetailWithNav(w http.ResponseWriter, r *http.Request, actor *auth.SessionUser, projectID int64, activeNav, notice, errMsg string) {
	proj, members, logs, role, err := h.repo.GetDetail(r.Context(), projectID, actor)
	if err != nil {
		if errors.Is(err, ErrProjectNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, ErrForbidden) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		http.Error(w, "Failed to load project workspace.", http.StatusInternalServerError)
		return
	}

	allUsers, _ := h.userRepo.ListActive(r.Context())
	stats, insts, _ := h.repo.GetProjectDashboard(r.Context(), projectID)
	var ovStats *overview.DashboardStats
	if h.overviewRepo != nil {
		var scopedActor auth.SessionUser
		if actor != nil {
			scopedActor = *actor
		}
		scopedActor.ActiveProjectID = projectID
		if ds, ovErr := h.overviewRepo.LoadDashboard(r.Context(), &scopedActor); ovErr == nil {
			ovStats = &ds
		}
	}
	projCases, _ := h.repo.ListTestCases(r.Context(), projectID, actor)
	assignedMap := make(map[int64]bool, len(projCases))
	for _, tc := range projCases {
		assignedMap[tc.TestCaseID] = true
	}
	var libCases []library.TestCase
	var categories []library.Category
	if h.libraryRepo != nil {
		res, _ := h.libraryRepo.List(r.Context(), library.ListFilter{Page: 1, PageSize: 100, SortBy: "name", ProjectID: projectID})
		libCases = res.Items
		categories, _ = h.libraryRepo.ListCategories(r.Context())
	}

	data := DetailPageData{
		Shell:        web.ShellDataForUser(proj.Name+" | Verity QA", proj.Name, activeNav, actor),
		Project:      proj,
		Stats:        stats,
		Overview:     ovStats,
		Instances:    insts,
		Members:      members,
		TestCases:    projCases,
		AssignedMap:  assignedMap,
		LibraryCases: libCases,
		Categories:   categories,
		AuditLogs:    logs,
		AllUsers:     allUsers,
		Statuses:     ValidStatuses,
		ProjectRoles: ValidProjectRoles,
		UserRole:     role,
		CanManage:    CanManageProject(actor, role),
		Notice:       notice,
		Error:        errMsg,
	}

	if web.IsHTMX(r) && r.Header.Get("HX-Target") == "project-detail-content" {
		h.renderer.RenderBlock(w, http.StatusOK, "project_detail.html", "project_detail_content", data)
		return
	}
	h.renderer.RenderStatus(w, r, http.StatusOK, "project_detail.html", data)
}

func (h *Handler) renderListOrTable(w http.ResponseWriter, r *http.Request, status int, data ListPageData) {
	if web.IsHTMX(r) && r.Header.Get("HX-Target") == "projects-table" {
		h.renderer.RenderBlock(w, status, "projects.html", "projects_table", data)
		return
	}
	h.renderer.RenderStatus(w, r, status, "projects.html", data)
}

func (h *Handler) renderListError(w http.ResponseWriter, r *http.Request, actor *auth.SessionUser, status int, msg string) {
	list, _ := h.repo.List(r.Context(), actor, "", "", "")
	allUsers, _ := h.userRepo.ListActive(r.Context())
	data := ListPageData{
		Shell:     web.ShellDataForUser("Projects | Verity QA", "Projects", "projects", actor),
		Projects:  list,
		AllUsers:  allUsers,
		Statuses:  ValidStatuses,
		CanCreate: CanCreateProject(actor),
		Error:     msg,
	}
	if web.IsHTMX(r) {
		w.Header().Set("HX-Trigger", "closeModals")
		h.renderer.RenderBlock(w, status, "projects.html", "projects_content", data)
		return
	}
	h.renderer.RenderStatus(w, r, status, "projects.html", data)
}
