package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"verity-qa/internal/auth"
	"verity-qa/internal/comments"
	"verity-qa/internal/defects"
	"verity-qa/internal/excel"
	"verity-qa/internal/executions"
	"verity-qa/internal/library"
	"verity-qa/internal/overview"
	"verity-qa/internal/projects"
	"verity-qa/internal/releases"
	"verity-qa/internal/reports"
	"verity-qa/internal/traceability"
	"verity-qa/internal/users"
	"verity-qa/internal/web"
)

type stubPinger struct{ err error }

func (s stubPinger) Ping(_ context.Context) error { return s.err }

type memSessionStore struct {
	users map[string]*auth.SessionUser
}

func (m *memSessionStore) Authenticate(_ context.Context, _, _ string) (*auth.SessionUser, error) {
	return nil, auth.ErrInvalidCredentials
}
func (m *memSessionStore) CreateSession(_ context.Context, _ int64, _ time.Duration) (string, string, error) {
	return "tok", "csrf", nil
}
func (m *memSessionStore) GetSessionUser(_ context.Context, rawToken string) (*auth.SessionUser, error) {
	u, ok := m.users[rawToken]
	if !ok {
		return nil, auth.ErrSessionNotFound
	}
	return u, nil
}
func (m *memSessionStore) DeleteSession(_ context.Context, _ string) error { return nil }

type memUserRepo struct {
	list []users.User
}

func (m *memUserRepo) List(_ context.Context, _, _, _ string) ([]users.User, error) {
	return m.list, nil
}
func (m *memUserRepo) ListActive(_ context.Context) ([]users.User, error) { return m.list, nil }
func (m *memUserRepo) GetByID(_ context.Context, id int64) (users.User, error) {
	for _, u := range m.list {
		if u.ID == id {
			return u, nil
		}
	}
	return users.User{}, users.ErrUserNotFound
}
func (m *memUserRepo) Create(_ context.Context, in users.CreateInput, _ int64) (users.User, error) {
	for _, u := range m.list {
		if strings.EqualFold(u.Email, in.Email) {
			return users.User{}, users.ErrDuplicateEmail
		}
	}
	u := users.User{
		ID:         int64(len(m.list) + 1),
		Email:      in.Email,
		FullName:   in.FullName,
		Initials:   users.ComputeInitials(in.FullName),
		AvatarTone: "indigo",
		Role:       in.Role,
		IsActive:   true,
	}
	m.list = append(m.list, u)
	return u, nil
}
func (m *memUserRepo) Update(_ context.Context, id int64, in users.UpdateInput, _ int64) (users.User, error) {
	for i, u := range m.list {
		if u.ID == id {
			u.FullName = in.FullName
			u.Email = in.Email
			u.Role = in.Role
			m.list[i] = u
			return u, nil
		}
	}
	return users.User{}, users.ErrUserNotFound
}
func (m *memUserRepo) SetActive(_ context.Context, id int64, active bool, _ int64) (users.User, error) {
	for i, u := range m.list {
		if u.ID == id {
			u.IsActive = active
			m.list[i] = u
			return u, nil
		}
	}
	return users.User{}, users.ErrUserNotFound
}

type memProjectRepo struct {
	items     []projects.Project
	members   map[int64][]projects.Member
	testCases map[int64][]projects.ProjectTestCase
}

func (m *memProjectRepo) List(_ context.Context, actor *auth.SessionUser, _, _, _ string) ([]projects.Project, error) {
	if actor != nil && actor.Role == "admin" {
		return m.items, nil
	}
	var out []projects.Project
	for _, p := range m.items {
		for _, mem := range m.members[p.ID] {
			if mem.UserID == actor.ID {
				out = append(out, p)
				break
			}
		}
	}
	return out, nil
}

func (m *memProjectRepo) GetDetail(_ context.Context, projectID int64, actor *auth.SessionUser) (projects.Project, []projects.Member, []projects.AuditEntry, string, error) {
	for _, p := range m.items {
		if p.ID == projectID {
			if actor.Role == "admin" {
				return p, m.members[p.ID], nil, "admin", nil
			}
			for _, mem := range m.members[p.ID] {
				if mem.UserID == actor.ID {
					return p, m.members[p.ID], nil, mem.ProjectRole, nil
				}
			}
			return projects.Project{}, nil, nil, "", projects.ErrForbidden
		}
	}
	return projects.Project{}, nil, nil, "", projects.ErrProjectNotFound
}

func (m *memProjectRepo) GetProjectDashboard(_ context.Context, _ int64) (projects.ProjectStats, []projects.ProjectInstanceSummary, error) {
	return projects.ProjectStats{TotalInstances: 1, ActiveInstances: 1, ApplicableCases: 2, PassedCases: 1, CompletionPct: 50}, nil, nil
}

func (m *memProjectRepo) Create(_ context.Context, in projects.CreateInput, actor *auth.SessionUser) (projects.Project, error) {
	if !projects.CanCreateProject(actor) {
		return projects.Project{}, projects.ErrForbidden
	}
	id := int64(len(m.items) + 1)
	p := projects.Project{
		ID:          id,
		Code:        "PRJ-001",
		Name:        in.Name,
		Description: in.Description,
		OwnerID:     actor.ID,
		OwnerName:   actor.FullName,
		Status:      "Active",
		Initials:    users.ComputeInitials(in.Name),
		AvatarTone:  "indigo",
		UpdatedAt:   time.Now(),
	}
	m.items = append(m.items, p)
	m.members[id] = []projects.Member{{ProjectID: id, UserID: actor.ID, FullName: actor.FullName, ProjectRole: "project_owner"}}
	return p, nil
}

func (m *memProjectRepo) Update(_ context.Context, projectID int64, in projects.UpdateInput, actor *auth.SessionUser) (projects.Project, error) {
	p, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return projects.Project{}, err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.Project{}, projects.ErrForbidden
	}
	p.Name = in.Name
	p.Status = in.Status
	m.items[0] = p
	return p, nil
}

func (m *memProjectRepo) Archive(_ context.Context, projectID int64, actor *auth.SessionUser) (projects.Project, error) {
	p, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return projects.Project{}, err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.Project{}, projects.ErrForbidden
	}
	p.Status = "Archived"
	m.items[0] = p
	return p, nil
}
func (m *memProjectRepo) Restore(_ context.Context, projectID int64, actor *auth.SessionUser) (projects.Project, error) {
	p, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return projects.Project{}, err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.Project{}, projects.ErrForbidden
	}
	p.Status = "Active"
	m.items[0] = p
	return p, nil
}
func (m *memProjectRepo) Delete(_ context.Context, projectID int64, actor *auth.SessionUser) error {
	_, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.ErrForbidden
	}
	for i, p := range m.items {
		if p.ID == projectID {
			m.items = append(m.items[:i], m.items[i+1:]...)
			delete(m.members, projectID)
			delete(m.testCases, projectID)
			return nil
		}
	}
	return projects.ErrProjectNotFound
}
func (m *memProjectRepo) UpsertMember(_ context.Context, projectID, userID int64, projectRole string, actor *auth.SessionUser) error {
	_, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.ErrForbidden
	}
	m.members[projectID] = append(m.members[projectID], projects.Member{ProjectID: projectID, UserID: userID, ProjectRole: projectRole})
	return nil
}

func (m *memProjectRepo) RemoveMember(_ context.Context, projectID, userID int64, actor *auth.SessionUser) error {
	p, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.ErrForbidden
	}
	if p.OwnerID == userID {
		return projects.ErrOwnerRemoval
	}
	return nil
}

func (m *memProjectRepo) ListTestCases(_ context.Context, projectID int64, actor *auth.SessionUser) ([]projects.ProjectTestCase, error) {
	if _, _, _, _, err := m.GetDetail(context.Background(), projectID, actor); err != nil {
		return nil, err
	}
	if m.testCases == nil {
		return nil, nil
	}
	return m.testCases[projectID], nil
}

func (m *memProjectRepo) AddTestCases(_ context.Context, projectID int64, testCaseIDs []int64, actor *auth.SessionUser) (int, error) {
	_, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return 0, err
	}
	if !projects.CanManageProject(actor, role) {
		return 0, projects.ErrForbidden
	}
	if m.testCases == nil {
		m.testCases = make(map[int64][]projects.ProjectTestCase)
	}
	existing := make(map[int64]bool)
	for _, tc := range m.testCases[projectID] {
		existing[tc.TestCaseID] = true
	}
	added := 0
	for _, id := range testCaseIDs {
		if id <= 0 || existing[id] {
			continue
		}
		existing[id] = true
		m.testCases[projectID] = append(m.testCases[projectID], projects.ProjectTestCase{
			TestCaseID:    id,
			Code:          fmt.Sprintf("TC-%d", id),
			Title:         fmt.Sprintf("Case %d", id),
			CategoryName:  "Functional",
			Priority:      "High",
			VersionNumber: 1,
		})
		added++
	}
	return added, nil
}

func (m *memProjectRepo) RemoveTestCase(_ context.Context, projectID, testCaseID int64, actor *auth.SessionUser) error {
	_, _, _, role, err := m.GetDetail(context.Background(), projectID, actor)
	if err != nil {
		return err
	}
	if !projects.CanManageProject(actor, role) {
		return projects.ErrForbidden
	}
	if m.testCases == nil {
		return nil
	}
	var kept []projects.ProjectTestCase
	for _, tc := range m.testCases[projectID] {
		if tc.TestCaseID != testCaseID {
			kept = append(kept, tc)
		}
	}
	m.testCases[projectID] = kept
	return nil
}

type memExecutionRepo struct {
	instances        []executions.Instance
	cases            map[int64][]executions.InstanceCase
	history          map[int64][]executions.ExecutionRecord
	evidence         map[int64]executions.EvidenceItem
	projRepo         *memProjectRepo
	searchQuery      string
	searchCategoryID int64
	searchAvailable  bool
}

func (m *memExecutionRepo) List(_ context.Context, _ *auth.SessionUser, _ executions.ListFilter) ([]executions.Instance, error) {
	return m.instances, nil
}
func (m *memExecutionRepo) ListCategories(_ context.Context) ([]executions.CategoryOption, error) {
	return []executions.CategoryOption{
		{ID: 1, Name: "Functional"},
		{ID: 2, Name: "Unit"},
	}, nil
}
func (m *memExecutionRepo) GetDetail(_ context.Context, instanceID int64, actor *auth.SessionUser) (executions.Instance, []executions.InstanceCase, executions.InstanceDashboard, string, error) {
	for _, inst := range m.instances {
		if inst.ID == instanceID {
			role := "admin"
			if actor.Role != "admin" {
				_, _, _, r, err := m.projRepo.GetDetail(context.Background(), inst.ProjectID, actor)
				if err != nil {
					return executions.Instance{}, nil, executions.InstanceDashboard{}, "", executions.ErrForbidden
				}
				role = r
			}
			items := m.cases[instanceID]
			dash := executions.InstanceDashboard{}
			for _, c := range items {
				if c.LatestStatus == "Not applicable" {
					dash.NotApplicable++
					continue
				}
				dash.TotalCases++
				switch c.LatestStatus {
				case "Passed":
					dash.Passed++
				case "Failed":
					dash.Failed++
				case "Blocked":
					dash.Blocked++
				case "In progress":
					dash.InProgress++
				default:
					dash.NotRun++
				}
			}
			return inst, items, dash, role, nil
		}
	}
	return executions.Instance{}, nil, executions.InstanceDashboard{}, "", executions.ErrInstanceNotFound
}
func (m *memExecutionRepo) SearchLibraryCases(_ context.Context, _ int64, query string, categoryID int64, availableOnly bool) ([]executions.LibraryCaseOption, error) {
	m.searchQuery = query
	m.searchCategoryID = categoryID
	m.searchAvailable = availableOnly
	return []executions.LibraryCaseOption{{ID: 1, Code: "TC-2048", Title: "Create workspace", Priority: "High", VersionNumber: 1}}, nil
}
func (m *memExecutionRepo) CreateInstance(_ context.Context, in executions.CreateInstanceInput, actor *auth.SessionUser) (executions.Instance, error) {
	if actor.Role != "admin" && actor.Role != "qa_lead" {
		return executions.Instance{}, executions.ErrForbidden
	}
	id := int64(len(m.instances) + 1)
	inst := executions.Instance{
		ID: id, ProjectID: in.ProjectID, ProjectCode: "PRJ-001", ProjectName: "TaskHub",
		Name: in.Name, BuildVersion: in.BuildVersion, Environment: in.Environment,
		OwnerID: actor.ID, OwnerName: actor.FullName, OwnerInitials: actor.Initials,
		Status: "Not started",
	}
	m.instances = append(m.instances, inst)
	if m.projRepo != nil && m.projRepo.testCases != nil {
		allowedCat := make(map[string]bool)
		for _, cid := range in.CategoryIDs {
			switch cid {
			case 1:
				allowedCat["Functional"] = true
			case 2:
				allowedCat["Unit"] = true
			}
		}
		for _, ptc := range m.projRepo.testCases[in.ProjectID] {
			if len(in.CategoryIDs) > 0 && !allowedCat[ptc.CategoryName] {
				continue
			}
			m.cases[id] = append(m.cases[id], executions.InstanceCase{
				ID:            int64(len(m.cases[id]) + 100),
				InstanceID:    id,
				TestCaseID:    ptc.TestCaseID,
				TestCaseCode:  ptc.Code,
				VersionID:     ptc.TestCaseID,
				VersionNumber: ptc.VersionNumber,
				Title:         ptc.Title,
				Priority:      ptc.Priority,
				CategoryName:  ptc.CategoryName,
				LatestStatus:  "Not run",
			})
		}
	}
	return inst, nil
}
func (m *memExecutionRepo) UpdateInstance(_ context.Context, instanceID int64, in executions.UpdateInstanceInput, actor *auth.SessionUser) (executions.Instance, error) {
	inst, _, _, role, err := m.GetDetail(context.Background(), instanceID, actor)
	if err != nil {
		return executions.Instance{}, err
	}
	if !executions.CanManageInstance(actor, role) {
		return executions.Instance{}, executions.ErrForbidden
	}
	inst.Name = in.Name
	return inst, nil
}
func (m *memExecutionRepo) TransitionStatus(_ context.Context, instanceID int64, action string, actor *auth.SessionUser) (executions.Instance, error) {
	inst, _, _, role, err := m.GetDetail(context.Background(), instanceID, actor)
	if err != nil {
		return executions.Instance{}, err
	}
	if !executions.CanManageInstance(actor, role) {
		return executions.Instance{}, executions.ErrForbidden
	}
	if action == "start" {
		inst.Status = "In progress"
	}
	m.instances[0] = inst
	return inst, nil
}
func (m *memExecutionRepo) AddCases(_ context.Context, instanceID int64, testCaseIDs []int64, assigneeID *int64, actor *auth.SessionUser) (int, error) {
	_, _, _, role, err := m.GetDetail(context.Background(), instanceID, actor)
	if err != nil {
		return 0, err
	}
	if !executions.CanManageInstance(actor, role) {
		return 0, executions.ErrForbidden
	}
	added := 0
	for _, tcID := range testCaseIDs {
		cid := int64(len(m.cases[instanceID]) + 1)
		m.cases[instanceID] = append(m.cases[instanceID], executions.InstanceCase{
			ID: cid, InstanceID: instanceID, TestCaseID: tcID, TestCaseCode: "TC-2048",
			VersionID: 1, VersionNumber: 1, Title: "Create workspace", Priority: "High",
			AssigneeID: assigneeID, LatestStatus: "Not run",
		})
		added++
	}
	return added, nil
}
func (m *memExecutionRepo) AssignCase(_ context.Context, instanceID, caseItemID int64, assigneeID *int64, actor *auth.SessionUser) error {
	_, _, _, role, err := m.GetDetail(context.Background(), instanceID, actor)
	if err != nil {
		return err
	}
	if !executions.CanManageInstance(actor, role) {
		return executions.ErrForbidden
	}
	for i, c := range m.cases[instanceID] {
		if c.ID == caseItemID {
			m.cases[instanceID][i].AssigneeID = assigneeID
			return nil
		}
	}
	return executions.ErrCaseItemNotFound
}
func (m *memExecutionRepo) RemoveCase(_ context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) error {
	_, _, _, role, err := m.GetDetail(context.Background(), instanceID, actor)
	if err != nil {
		return err
	}
	if !executions.CanManageInstance(actor, role) {
		return executions.ErrForbidden
	}
	if len(m.history[caseItemID]) > 0 {
		return executions.ErrAlreadyExecuted
	}
	return nil
}
func (m *memExecutionRepo) GetCaseDetail(_ context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) (executions.Instance, executions.InstanceCase, []executions.ExecutionRecord, string, error) {
	inst, items, _, role, err := m.GetDetail(context.Background(), instanceID, actor)
	if err != nil {
		return executions.Instance{}, executions.InstanceCase{}, nil, "", err
	}
	for _, c := range items {
		if c.ID == caseItemID {
			return inst, c, m.history[caseItemID], role, nil
		}
	}
	return executions.Instance{}, executions.InstanceCase{}, nil, "", executions.ErrCaseItemNotFound
}
func (m *memExecutionRepo) RecordExecution(_ context.Context, instanceID, caseItemID int64, in executions.RecordExecutionInput, ev *executions.NewEvidenceInput, actor *auth.SessionUser) (executions.ExecutionRecord, error) {
	_, item, _, role, err := m.GetCaseDetail(context.Background(), instanceID, caseItemID, actor)
	if err != nil {
		return executions.ExecutionRecord{}, err
	}
	if !executions.CanExecuteCase(actor, role, item.AssigneeID) {
		return executions.ExecutionRecord{}, executions.ErrForbidden
	}
	eid := int64(len(m.history[caseItemID]) + 1)
	rec := executions.ExecutionRecord{
		ID: eid, InstanceCaseID: caseItemID, VersionID: item.VersionID, VersionNumber: item.VersionNumber,
		ExecutedBy: actor.ID, ExecutorName: actor.FullName, Status: in.Status,
		ActualResult: in.ActualResult, Notes: in.Notes, ExecutedAt: time.Now(),
	}
	if ev != nil {
		evID := int64(len(m.evidence) + 1)
		evItem := executions.EvidenceItem{
			ID: evID, Code: "EV-2001", ExecutionID: eid, FileName: ev.FileName,
			ContentType: ev.ContentType, FileSizeBytes: ev.FileSizeBytes, StorageKey: ev.StorageKey,
		}
		m.evidence[evID] = evItem
		rec.Evidence = []executions.EvidenceItem{evItem}
	}
	m.history[caseItemID] = append([]executions.ExecutionRecord{rec}, m.history[caseItemID]...)
	for i, c := range m.cases[instanceID] {
		if c.ID == caseItemID {
			m.cases[instanceID][i].LatestStatus = in.Status
			m.cases[instanceID][i].ExecutionCount = len(m.history[caseItemID])
		}
	}
	return rec, nil
}
func (m *memExecutionRepo) AddExecutionEvidence(_ context.Context, _, caseItemID, execID int64, ev executions.NewEvidenceInput, _ *auth.SessionUser) error {
	evID := int64(len(m.evidence) + 1)
	item := executions.EvidenceItem{
		ID: evID, Code: fmt.Sprintf("EV-%d", 2000+evID), ExecutionID: execID,
		FileName: ev.FileName, ContentType: ev.ContentType, FileSizeBytes: ev.FileSizeBytes, StorageKey: ev.StorageKey,
	}
	m.evidence[evID] = item
	if recs := m.history[caseItemID]; len(recs) > 0 {
		m.history[caseItemID][0].Evidence = append(m.history[caseItemID][0].Evidence, item)
	}
	return nil
}
func (m *memExecutionRepo) GetEvidenceForDownload(_ context.Context, evidenceID int64, actor *auth.SessionUser) (executions.EvidenceItem, error) {
	ev, ok := m.evidence[evidenceID]
	if !ok {
		return executions.EvidenceItem{}, executions.ErrEvidenceNotFound
	}
	if actor.Role != "admin" {
		// Check project 1 membership for test.
		if _, _, _, _, err := m.projRepo.GetDetail(context.Background(), 1, actor); err != nil {
			return executions.EvidenceItem{}, executions.ErrForbidden
		}
	}
	return ev, nil
}

type memDefectRepo struct {
	items    []defects.Defect
	evidence map[int64][]executions.EvidenceItem
	byEvID   map[int64]executions.EvidenceItem
	projRepo *memProjectRepo
}

type memCommentsRepo struct {
	executionCases     map[int64][]comments.Comment
	defects            map[int64][]comments.Comment
	mentionUsers       []comments.MentionUser
	notifications      map[int64][]comments.MentionNotification
	nextNotificationID int64
}

func (m *memCommentsRepo) ListExecutionCase(_ context.Context, _, caseItemID int64, _ *auth.SessionUser) ([]comments.Comment, error) {
	return m.executionCases[caseItemID], nil
}
func (m *memCommentsRepo) MentionUsersForExecutionCase(_ context.Context, _, _ int64, actor *auth.SessionUser) ([]comments.MentionUser, error) {
	return m.otherMentionUsers(actor), nil
}
func (m *memCommentsRepo) AddExecutionCase(_ context.Context, _, caseItemID int64, body string, mentionIDs []int64, actor *auth.SessionUser) error {
	if actor == nil || actor.Role == "viewer" {
		return comments.ErrForbidden
	}
	m.executionCases[caseItemID] = append(m.executionCases[caseItemID], comments.Comment{
		ID: int64(len(m.executionCases[caseItemID]) + 1), AuthorName: actor.FullName, AuthorInitials: actor.Initials,
		AuthorTone: actor.AvatarTone, Body: body, CreatedAt: time.Now(),
	})
	m.addNotifications(actor, body, mentionIDs, "/executions/1/cases/"+strconv.FormatInt(caseItemID, 10))
	return nil
}
func (m *memCommentsRepo) ListDefect(_ context.Context, defectID int64, _ *auth.SessionUser) ([]comments.Comment, error) {
	return m.defects[defectID], nil
}
func (m *memCommentsRepo) MentionUsersForDefect(_ context.Context, _ int64, actor *auth.SessionUser) ([]comments.MentionUser, error) {
	return m.otherMentionUsers(actor), nil
}
func (m *memCommentsRepo) AddDefect(_ context.Context, defectID int64, body string, mentionIDs []int64, actor *auth.SessionUser) error {
	if actor == nil || actor.Role == "viewer" {
		return comments.ErrForbidden
	}
	m.defects[defectID] = append(m.defects[defectID], comments.Comment{
		ID: int64(len(m.defects[defectID]) + 1), AuthorName: actor.FullName, AuthorInitials: actor.Initials,
		AuthorTone: actor.AvatarTone, Body: body, CreatedAt: time.Now(),
	})
	m.addNotifications(actor, body, mentionIDs, "/defects/"+strconv.FormatInt(defectID, 10))
	return nil
}
func (m *memCommentsRepo) otherMentionUsers(actor *auth.SessionUser) []comments.MentionUser {
	var list []comments.MentionUser
	for _, user := range m.mentionUsers {
		if actor == nil || actor.ID != user.ID {
			list = append(list, user)
		}
	}
	return list
}
func (m *memCommentsRepo) addNotifications(actor *auth.SessionUser, body string, mentionIDs []int64, href string) {
	for _, mentionID := range mentionIDs {
		if mentionID != comments.MentionAllID {
			continue
		}
		mentionIDs = make([]int64, 0, len(m.mentionUsers))
		for _, user := range m.mentionUsers {
			if user.ID != actor.ID {
				mentionIDs = append(mentionIDs, user.ID)
			}
		}
		break
	}
	for _, userID := range mentionIDs {
		m.nextNotificationID++
		m.notifications[userID] = append(m.notifications[userID], comments.MentionNotification{
			ID: m.nextNotificationID, ActorName: actor.FullName, Body: body, CreatedAt: time.Now(), Href: href,
		})
	}
}
func (m *memCommentsRepo) ListMentionNotifications(_ context.Context, userID int64) ([]comments.MentionNotification, error) {
	return m.notifications[userID], nil
}
func (m *memCommentsRepo) ReadMentionNotification(_ context.Context, notificationID, userID int64) (string, error) {
	for i := range m.notifications[userID] {
		if m.notifications[userID][i].ID == notificationID {
			m.notifications[userID][i].Read = true
			return m.notifications[userID][i].Href, nil
		}
	}
	return "", comments.ErrNotificationNotFound
}

func (m *memDefectRepo) List(_ context.Context, _ *auth.SessionUser, _ defects.ListFilter) ([]defects.Defect, error) {
	return m.items, nil
}
func (m *memDefectRepo) ListFailedExecutions(_ context.Context, _ *auth.SessionUser) ([]defects.FailedExecutionOption, error) {
	return []defects.FailedExecutionOption{{ExecutionID: 1, InstanceName: "Sprint 24", TestCaseID: 1, TestCaseCode: "TC-2048"}}, nil
}
func (m *memDefectRepo) GetDetail(_ context.Context, id int64, actor *auth.SessionUser) (defects.Defect, []executions.EvidenceItem, []defects.AuditEntry, string, error) {
	for _, d := range m.items {
		if d.ID == id {
			role := "admin"
			if actor.Role != "admin" {
				_, _, _, r, err := m.projRepo.GetDetail(context.Background(), d.ProjectID, actor)
				if err != nil {
					return defects.Defect{}, nil, nil, "", defects.ErrForbidden
				}
				role = r
			}
			return d, m.evidence[id], nil, role, nil
		}
	}
	return defects.Defect{}, nil, nil, "", defects.ErrDefectNotFound
}
func (m *memDefectRepo) Create(_ context.Context, in defects.CreateInput, ev *executions.NewEvidenceInput, actor *auth.SessionUser) (defects.Defect, error) {
	if actor.Role != "admin" {
		_, _, _, role, err := m.projRepo.GetDetail(context.Background(), in.ProjectID, actor)
		if err != nil || !defects.CanEditDefect(actor, role) {
			return defects.Defect{}, defects.ErrForbidden
		}
	}
	id := int64(len(m.items) + 1)
	d := defects.Defect{
		ID: id, Code: "BUG-462", ProjectID: in.ProjectID, ProjectCode: "PRJ-001", ProjectName: "TaskHub",
		TestExecutionID: in.TestExecutionID, TestCaseID: in.TestCaseID, Title: in.Title,
		Description: in.Description, Severity: in.Severity, Priority: in.Priority,
		Status: "Open", ReportedBy: actor.ID, ReporterName: actor.FullName,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	m.items = append(m.items, d)
	if ev != nil {
		evID := int64(len(m.byEvID) + 1)
		evItem := executions.EvidenceItem{
			ID: evID, Code: "EV-2002", FileName: ev.FileName, ContentType: ev.ContentType,
			FileSizeBytes: ev.FileSizeBytes, StorageKey: ev.StorageKey,
		}
		m.evidence[id] = append(m.evidence[id], evItem)
		m.byEvID[evID] = evItem
	}
	return d, nil
}
func (m *memDefectRepo) Update(_ context.Context, id int64, in defects.UpdateInput, actor *auth.SessionUser) (defects.Defect, error) {
	d, _, _, role, err := m.GetDetail(context.Background(), id, actor)
	if err != nil {
		return defects.Defect{}, err
	}
	if !defects.CanEditDefect(actor, role) {
		return defects.Defect{}, defects.ErrForbidden
	}
	d.Title = in.Title
	d.Status = in.Status
	d.Severity = in.Severity
	m.items[0] = d
	return d, nil
}
func (m *memDefectRepo) AddEvidence(_ context.Context, defectID int64, ev executions.NewEvidenceInput, actor *auth.SessionUser) error {
	_, _, _, role, err := m.GetDetail(context.Background(), defectID, actor)
	if err != nil {
		return err
	}
	if !defects.CanEditDefect(actor, role) {
		return defects.ErrForbidden
	}
	evID := int64(len(m.byEvID) + 1)
	evItem := executions.EvidenceItem{
		ID: evID, Code: "EV-2003", FileName: ev.FileName, ContentType: ev.ContentType,
		FileSizeBytes: ev.FileSizeBytes, StorageKey: ev.StorageKey,
	}
	m.evidence[defectID] = append(m.evidence[defectID], evItem)
	m.byEvID[evID] = evItem
	return nil
}
func (m *memDefectRepo) GetEvidenceForDownload(_ context.Context, evidenceID int64, actor *auth.SessionUser) (executions.EvidenceItem, error) {
	ev, ok := m.byEvID[evidenceID]
	if !ok {
		return executions.EvidenceItem{}, defects.ErrEvidenceNotFound
	}
	if actor.Role != "admin" {
		if _, _, _, _, err := m.projRepo.GetDetail(context.Background(), 1, actor); err != nil {
			return executions.EvidenceItem{}, defects.ErrForbidden
		}
	}
	return ev, nil
}

type memTraceRepo struct {
	reqs     []traceability.Requirement
	linked   map[int64][]traceability.LinkedTestCase
	projRepo *memProjectRepo
}

func (m *memTraceRepo) List(_ context.Context, _ *auth.SessionUser, _ traceability.Filter) ([]traceability.Requirement, traceability.Summary, error) {
	var s traceability.Summary
	for _, r := range m.reqs {
		s.Total++
		if r.LinkedCount > 0 {
			s.Covered++
		} else {
			s.Uncovered++
		}
	}
	if s.Total > 0 {
		s.CoveragePct = (s.Covered * 100) / s.Total
	}
	return m.reqs, s, nil
}
func (m *memTraceRepo) GetDetail(_ context.Context, id int64, actor *auth.SessionUser) (traceability.Requirement, []traceability.LinkedTestCase, string, error) {
	for _, r := range m.reqs {
		if r.ID == id {
			role := "admin"
			if actor.Role != "admin" {
				_, _, _, roleVal, err := m.projRepo.GetDetail(context.Background(), r.ProjectID, actor)
				if err != nil {
					return traceability.Requirement{}, nil, "", traceability.ErrForbidden
				}
				role = roleVal
			}
			return r, m.linked[id], role, nil
		}
	}
	return traceability.Requirement{}, nil, "", traceability.ErrReqNotFound
}
func (m *memTraceRepo) Create(_ context.Context, in traceability.CreateInput, actor *auth.SessionUser) (traceability.Requirement, error) {
	if !traceability.CanManageRequirements(actor, "admin") && actor.Role != "admin" {
		return traceability.Requirement{}, traceability.ErrForbidden
	}
	id := int64(len(m.reqs) + 1)
	r := traceability.Requirement{
		ID: id, ProjectID: in.ProjectID, ProjectCode: "PRJ-001", ProjectName: "TaskHub",
		Code: "REQ-101", Title: in.Title, Description: in.Description,
		Priority: in.Priority, Status: in.Status, LinkedCount: len(in.TestCaseIDs),
		CoverageLabel: "Uncovered", LatestStatus: "Not run",
	}
	if r.LinkedCount > 0 {
		r.CoverageLabel = "Covered"
		for _, tcID := range in.TestCaseIDs {
			m.linked[id] = append(m.linked[id], traceability.LinkedTestCase{TestCaseID: tcID, Code: "TC-2048", Title: "Create workspace", Priority: "High", VersionNumber: 1, LatestExec: "Passed"})
		}
	}
	m.reqs = append(m.reqs, r)
	return r, nil
}
func (m *memTraceRepo) Update(_ context.Context, id int64, in traceability.UpdateInput, actor *auth.SessionUser) (traceability.Requirement, error) {
	r, _, role, err := m.GetDetail(context.Background(), id, actor)
	if err != nil {
		return traceability.Requirement{}, err
	}
	if !traceability.CanManageRequirements(actor, role) {
		return traceability.Requirement{}, traceability.ErrForbidden
	}
	r.Title = in.Title
	m.reqs[0] = r
	return r, nil
}
func (m *memTraceRepo) LinkTestCases(_ context.Context, reqID int64, tcIDs []int64, actor *auth.SessionUser) (int, error) {
	_, _, role, err := m.GetDetail(context.Background(), reqID, actor)
	if err != nil {
		return 0, err
	}
	if !traceability.CanManageRequirements(actor, role) {
		return 0, traceability.ErrForbidden
	}
	for _, id := range tcIDs {
		m.linked[reqID] = append(m.linked[reqID], traceability.LinkedTestCase{TestCaseID: id, Code: "TC-2048", Title: "Create workspace", Priority: "High", VersionNumber: 1, LatestExec: "Not run"})
	}
	m.reqs[0].LinkedCount = len(m.linked[reqID])
	m.reqs[0].CoverageLabel = "Covered"
	return len(tcIDs), nil
}
func (m *memTraceRepo) UnlinkTestCase(_ context.Context, reqID, _ int64, actor *auth.SessionUser) error {
	_, _, role, err := m.GetDetail(context.Background(), reqID, actor)
	if err != nil {
		return err
	}
	if !traceability.CanManageRequirements(actor, role) {
		return traceability.ErrForbidden
	}
	m.linked[reqID] = nil
	m.reqs[0].LinkedCount = 0
	m.reqs[0].CoverageLabel = "Uncovered"
	return nil
}
func (m *memTraceRepo) AutoLink(_ context.Context, _ int64, actor *auth.SessionUser) (int, error) {
	if actor == nil || (actor.Role != "admin" && actor.Role != "qa_lead") {
		return 0, traceability.ErrForbidden
	}
	return 1, nil
}

type memReleaseRepo struct {
	items    []releases.Release
	projRepo *memProjectRepo
}

func (m *memReleaseRepo) List(_ context.Context, _ *auth.SessionUser, _ int64) ([]releases.Release, error) {
	return m.items, nil
}
func (m *memReleaseRepo) GetDetail(_ context.Context, id int64, actor *auth.SessionUser) (releases.Release, []releases.AssociatedInstance, string, error) {
	for _, r := range m.items {
		if r.ID == id {
			role := "admin"
			if actor.Role != "admin" {
				_, _, _, roleVal, err := m.projRepo.GetDetail(context.Background(), r.ProjectID, actor)
				if err != nil {
					return releases.Release{}, nil, "", releases.ErrForbidden
				}
				role = roleVal
			}
			return r, nil, role, nil
		}
	}
	return releases.Release{}, nil, "", releases.ErrReleaseNotFound
}
func (m *memReleaseRepo) Create(_ context.Context, in releases.CreateInput, actor *auth.SessionUser) (releases.Release, error) {
	if actor.Role != "admin" && actor.Role != "qa_lead" {
		return releases.Release{}, releases.ErrForbidden
	}
	r := releases.Release{
		ID: int64(len(m.items) + 1), ProjectID: in.ProjectID, ProjectCode: "PRJ-001", ProjectName: "TaskHub",
		Version: in.Version, Title: in.Title, Description: in.Description, InstanceCount: len(in.InstanceIDs),
	}
	releases.EvaluateReadiness(&r)
	m.items = append(m.items, r)
	return r, nil
}
func (m *memReleaseRepo) Update(_ context.Context, id int64, in releases.UpdateInput, actor *auth.SessionUser) (releases.Release, error) {
	r, _, role, err := m.GetDetail(context.Background(), id, actor)
	if err != nil {
		return releases.Release{}, err
	}
	if !releases.CanManageRelease(actor, role) {
		return releases.Release{}, releases.ErrForbidden
	}
	r.Version = in.Version
	r.InstanceCount = len(in.InstanceIDs)
	releases.EvaluateReadiness(&r)
	m.items[0] = r
	return r, nil
}

type stubReportRepo struct{}

func (stubReportRepo) Generate(_ context.Context, _ *auth.SessionUser, _ reports.Filter) (reports.ReportData, error) {
	return reports.ReportData{
		TotalExecuted: 12,
		TotalPassed:   10,
		TotalFailed:   2,
		ProjectSummaries: []reports.ProjectSummary{
			{ProjectID: 1, ProjectCode: "PRJ-001", ProjectName: "TaskHub", Instances: 1, TotalCases: 12, Passed: 10, Failed: 2, CompletionPct: 100},
		},
	}, nil
}

type stubOverviewRepo struct{}

func (stubOverviewRepo) LoadDashboard(_ context.Context, _ *auth.SessionUser) (overview.DashboardStats, error) {
	return overview.DashboardStats{ActiveProjects: 1, ActiveUsers: 2}, nil
}

type memLibraryRepo struct {
	cats     []library.Category
	cases    []library.TestCase
	versions map[int64][]library.Version
}

func (m *memLibraryRepo) ListCategories(_ context.Context) ([]library.Category, error) {
	return m.cats, nil
}
func (m *memLibraryRepo) CreateCategory(_ context.Context, name, desc string, actor *auth.SessionUser) (library.Category, error) {
	if !library.CanManageLibrary(actor) {
		return library.Category{}, library.ErrForbidden
	}
	c := library.Category{ID: int64(len(m.cats) + 1), Name: name, Description: desc}
	m.cats = append(m.cats, c)
	return c, nil
}
func (m *memLibraryRepo) DeleteCategory(_ context.Context, categoryID, migrateToCategoryID int64, actor *auth.SessionUser) error {
	if !library.CanManageLibrary(actor) {
		return library.ErrForbidden
	}
	if migrateToCategoryID > 0 {
		for i := range m.cases {
			if m.cases[i].CategoryID == categoryID {
				m.cases[i].CategoryID = migrateToCategoryID
			}
		}
	}
	var kept []library.Category
	for _, c := range m.cats {
		if c.ID != categoryID {
			kept = append(kept, c)
		}
	}
	m.cats = kept
	return nil
}
func (m *memLibraryRepo) ListVisibleProjects(_ context.Context, _ *auth.SessionUser) ([]library.ProjectOption, error) {
	return []library.ProjectOption{{ID: 1, Code: "PRJ-001", Name: "TaskHub"}}, nil
}
func (m *memLibraryRepo) Summary(_ context.Context) (library.SummaryStats, error) {
	var s library.SummaryStats
	for _, tc := range m.cases {
		if tc.Status != "Archived" {
			s.Total++
		}
		switch tc.Status {
		case "Approved":
			s.Approved++
		case "In review":
			s.InReview++
		case "Draft":
			s.Draft++
		}
	}
	return s, nil
}
func (m *memLibraryRepo) List(_ context.Context, f library.ListFilter) (library.ListResult, error) {
	return library.ListResult{Items: m.cases, TotalCount: len(m.cases), Page: 1, PageSize: 10, TotalPages: 1}, nil
}
func (m *memLibraryRepo) GetByID(_ context.Context, id int64, verNum int) (library.TestCase, []library.Version, library.Version, error) {
	for _, tc := range m.cases {
		if tc.ID == id {
			vers := m.versions[id]
			target := verNum
			if target <= 0 {
				target = tc.CurrentVersionNumber
			}
			for _, v := range vers {
				if v.VersionNumber == target {
					return tc, vers, v, nil
				}
			}
			return library.TestCase{}, nil, library.Version{}, library.ErrVersionNotFound
		}
	}
	return library.TestCase{}, nil, library.Version{}, library.ErrTestCaseNotFound
}
func (m *memLibraryRepo) Create(_ context.Context, in library.CreateInput, actor *auth.SessionUser) (library.TestCase, error) {
	if !library.CanManageLibrary(actor) {
		return library.TestCase{}, library.ErrForbidden
	}
	id := int64(len(m.cases) + 1)
	tc := library.TestCase{
		ID: id, Code: "TC-2048", CategoryID: in.CategoryID, CategoryName: "Core workflows",
		Module: in.Module, Priority: in.Priority, Status: in.Status, CurrentVersionNumber: 1,
		Title: in.Title, Description: in.Description, Preconditions: in.Preconditions,
		TestInputs: in.TestInputs, Steps: in.Steps, ExpectedResult: in.ExpectedResult,
		CreatedBy: actor.ID, CreatedByName: actor.FullName, UpdatedBy: actor.ID, UpdatedByName: actor.FullName,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	m.cases = append(m.cases, tc)
	m.versions[id] = []library.Version{{
		ID: 1, TestCaseID: id, VersionNumber: 1, Title: in.Title, Description: in.Description,
		Preconditions: in.Preconditions, TestInputs: in.TestInputs, Steps: in.Steps,
		ExpectedResult: in.ExpectedResult, CreatedBy: actor.ID, CreatedByName: actor.FullName, CreatedAt: time.Now(),
	}}
	return tc, nil
}
func (m *memLibraryRepo) Update(_ context.Context, id int64, in library.UpdateInput, actor *auth.SessionUser) (library.TestCase, error) {
	if !library.CanManageLibrary(actor) {
		return library.TestCase{}, library.ErrForbidden
	}
	for i, tc := range m.cases {
		if tc.ID == id {
			if code := strings.TrimSpace(strings.ToUpper(in.Code)); code != "" {
				tc.Code = code
			}
			nextVer := tc.CurrentVersionNumber + 1
			tc.CurrentVersionNumber = nextVer
			tc.Title = in.Title
			tc.Priority = in.Priority
			tc.Status = in.Status
			tc.Steps = in.Steps
			tc.ExpectedResult = in.ExpectedResult
			tc.UpdatedBy = actor.ID
			tc.UpdatedByName = actor.FullName
			m.cases[i] = tc
			newV := library.Version{
				ID: int64(nextVer), TestCaseID: id, VersionNumber: nextVer, Title: in.Title,
				Description: in.Description, Preconditions: in.Preconditions, TestInputs: in.TestInputs,
				Steps: in.Steps, ExpectedResult: in.ExpectedResult, CreatedBy: actor.ID, CreatedByName: actor.FullName, CreatedAt: time.Now(),
			}
			m.versions[id] = append([]library.Version{newV}, m.versions[id]...)
			return tc, nil
		}
	}
	return library.TestCase{}, library.ErrTestCaseNotFound
}
func (m *memLibraryRepo) Archive(_ context.Context, id int64, actor *auth.SessionUser) (library.TestCase, error) {
	if !library.CanManageLibrary(actor) {
		return library.TestCase{}, library.ErrForbidden
	}
	for i, tc := range m.cases {
		if tc.ID == id {
			tc.Status = "Archived"
			m.cases[i] = tc
			return tc, nil
		}
	}
	return library.TestCase{}, library.ErrTestCaseNotFound
}

func setupTestRouter(t *testing.T, pinger stubPinger) (http.Handler, *memUserRepo, *memProjectRepo) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Clean(filepath.Join(wd, "..", "..")))

	renderer, err := web.NewRenderer("web/templates")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	sessions := &memSessionStore{
		users: map[string]*auth.SessionUser{
			"admin-tok":  {ID: 1, Email: "admin@verity.qa", FullName: "Admin User", Initials: "AU", Role: "admin", IsActive: true, CSRFToken: "admin-csrf"},
			"eng-tok":    {ID: 2, Email: "eng@verity.qa", FullName: "QA Engineer", Initials: "QE", Role: "qa_engineer", IsActive: true, CSRFToken: "eng-csrf"},
			"viewer-tok": {ID: 3, Email: "viewer@verity.qa", FullName: "Viewer User", Initials: "VU", Role: "viewer", IsActive: true, CSRFToken: "viewer-csrf"},
		},
	}
	uRepo := &memUserRepo{list: []users.User{
		{ID: 1, Email: "admin@verity.qa", FullName: "Admin User", Initials: "AU", Role: "admin", IsActive: true},
		{ID: 2, Email: "eng@verity.qa", FullName: "QA Engineer", Initials: "QE", Role: "qa_engineer", IsActive: true},
	}}
	pRepo := &memProjectRepo{
		items: []projects.Project{
			{ID: 1, Code: "PRJ-001", Name: "TaskHub", OwnerID: 1, OwnerName: "Admin User", Status: "Active", Initials: "TH", UpdatedAt: time.Now()},
		},
		members: map[int64][]projects.Member{
			1: {{ProjectID: 1, UserID: 1, FullName: "Admin User", ProjectRole: "project_owner"}},
		},
	}

	lRepo := &memLibraryRepo{
		cats:     []library.Category{{ID: 1, Name: "Core workflows"}},
		versions: make(map[int64][]library.Version),
	}

	eRepo := &memExecutionRepo{
		cases:    make(map[int64][]executions.InstanceCase),
		history:  make(map[int64][]executions.ExecutionRecord),
		evidence: make(map[int64]executions.EvidenceItem),
		projRepo: pRepo,
	}
	evStorage, err := executions.NewLocalEvidenceStorage(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalEvidenceStorage failed: %v", err)
	}

	dRepo := &memDefectRepo{
		evidence: make(map[int64][]executions.EvidenceItem),
		byEvID:   make(map[int64]executions.EvidenceItem),
		projRepo: pRepo,
	}

	tRepo := &memTraceRepo{linked: make(map[int64][]traceability.LinkedTestCase), projRepo: pRepo}
	rRepo := &memReleaseRepo{projRepo: pRepo}
	commentsRepo := &memCommentsRepo{
		executionCases: make(map[int64][]comments.Comment),
		defects:        make(map[int64][]comments.Comment),
		mentionUsers: []comments.MentionUser{
			{ID: 1, FullName: "Admin User"},
			{ID: 2, FullName: "QA Engineer"},
		},
		notifications: make(map[int64][]comments.MentionNotification),
	}

	router := newRouter(AppDeps{
		Renderer:        renderer,
		Pinger:          pinger,
		AuthStore:       sessions,
		UserRepo:        uRepo,
		ProjectRepo:     pRepo,
		LibraryRepo:     lRepo,
		ExecutionRepo:   eRepo,
		DefectRepo:      dRepo,
		CommentsRepo:    commentsRepo,
		TraceRepo:       tRepo,
		ReleaseRepo:     rRepo,
		ReportRepo:      stubReportRepo{},
		ExcelHandler:    excel.NewHandler(excel.NewExporter(excel.DefaultTemplatePath, nil), nil, pRepo, renderer),
		EvidenceStorage: evStorage,
		OverviewRepo:    stubOverviewRepo{},
	})
	return router, uRepo, pRepo
}

func TestHealthAndReadyEndpoints(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", rec.Code)
	}

	recReady := httptest.NewRecorder()
	router.ServeHTTP(recReady, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if recReady.Code != http.StatusOK {
		t.Fatalf("expected 200 on /ready, got %d", recReady.Code)
	}

	routerDown, _, _ := setupTestRouter(t, stubPinger{err: errors.New("down")})
	recDown := httptest.NewRecorder()
	routerDown.ServeHTTP(recDown, httptest.NewRequest(http.MethodGet, "/ready", nil))
	if recDown.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /ready when DB down, got %d", recDown.Code)
	}
}

func TestAuthProtectionAndOverview(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// Unauthenticated GET / redirects to /login.
	recUnauth := httptest.NewRecorder()
	router.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/", nil))
	if recUnauth.Code != http.StatusSeeOther || recUnauth.Header().Get("Location") != "/login" {
		t.Fatalf("expected redirect to /login, got %d", recUnauth.Code)
	}

	// Authenticated GET / renders dashboard with logged-in user.
	reqAuth := httptest.NewRequest(http.MethodGet, "/", nil)
	reqAuth.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAuth := httptest.NewRecorder()
	router.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK || !strings.Contains(recAuth.Body.String(), "Admin User") {
		t.Fatalf("expected 200 dashboard with Admin User, got %d", recAuth.Code)
	}
}

func TestUserManagementAccessAndCRUD(t *testing.T) {
	router, uRepo, _ := setupTestRouter(t, stubPinger{})

	// Non-admin receives 403 on /users.
	reqEng := httptest.NewRequest(http.MethodGet, "/users", nil)
	reqEng.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recEng := httptest.NewRecorder()
	router.ServeHTTP(recEng, reqEng)
	if recEng.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin on /users, got %d", recEng.Code)
	}

	// Admin can create a user.
	form := url.Values{
		"full_name":  {"Maya Chen"},
		"email":      {"maya@verity.qa"},
		"role":       {"qa_lead"},
		"password":   {"StrongPass123!"},
		"csrf_token": {"admin-csrf"},
	}
	reqCreate := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(form.Encode()))
	reqCreate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqCreate.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusSeeOther && recCreate.Code != http.StatusOK {
		t.Fatalf("expected redirect or 200 after user creation, got %d", recCreate.Code)
	}
	if len(uRepo.list) != 3 {
		t.Fatalf("expected 3 users after creation, got %d", len(uRepo.list))
	}
}

func TestProjectPermissionsAndCRUD(t *testing.T) {
	router, _, pRepo := setupTestRouter(t, stubPinger{})

	// Non-member QA engineer cannot view PRJ-001 -> 403.
	reqDenied := httptest.NewRequest(http.MethodGet, "/projects/1", nil)
	reqDenied.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recDenied := httptest.NewRecorder()
	router.ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member project access, got %d", recDenied.Code)
	}

	// Admin adds QA engineer to PRJ-001.
	addForm := url.Values{"user_id": {"2"}, "project_role": {"qa_engineer"}, "csrf_token": {"admin-csrf"}}
	reqAdd := httptest.NewRequest(http.MethodPost, "/projects/1/members", strings.NewReader(addForm.Encode()))
	reqAdd.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAdd.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAdd := httptest.NewRecorder()
	router.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusSeeOther && recAdd.Code != http.StatusOK {
		t.Fatalf("expected member add to succeed, got %d", recAdd.Code)
	}

	// Now QA engineer can view PRJ-001 -> 200.
	reqAllowed := httptest.NewRequest(http.MethodGet, "/projects/1", nil)
	reqAllowed.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recAllowed := httptest.NewRecorder()
	router.ServeHTTP(recAllowed, reqAllowed)
	if recAllowed.Code != http.StatusOK {
		t.Fatalf("expected 200 for project member, got %d", recAllowed.Code)
	}
	reqManagerView := httptest.NewRequest(http.MethodGet, "/projects/1", nil)
	reqManagerView.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recManagerView := httptest.NewRecorder()
	router.ServeHTTP(recManagerView, reqManagerView)
	if !strings.Contains(recManagerView.Body.String(), "Delete project") || !strings.Contains(recManagerView.Body.String(), "This cannot be undone.") {
		t.Fatal("expected project managers to see the confirmed delete option")
	}

	// QA engineer cannot archive PRJ-001 -> 403.
	archForm := url.Values{"csrf_token": {"eng-csrf"}}
	reqArchDenied := httptest.NewRequest(http.MethodPost, "/projects/1/archive", strings.NewReader(archForm.Encode()))
	reqArchDenied.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqArchDenied.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recArchDenied := httptest.NewRecorder()
	router.ServeHTTP(recArchDenied, reqArchDenied)
	if recArchDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-manager archive, got %d", recArchDenied.Code)
	}
	reqDeleteDenied := httptest.NewRequest(http.MethodPost, "/projects/1/delete", strings.NewReader(archForm.Encode()))
	reqDeleteDenied.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDeleteDenied.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recDeleteDenied := httptest.NewRecorder()
	router.ServeHTTP(recDeleteDenied, reqDeleteDenied)
	if recDeleteDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-manager delete, got %d", recDeleteDenied.Code)
	}

	// Admin can archive PRJ-001.
	archAdminForm := url.Values{"csrf_token": {"admin-csrf"}}
	reqArchOK := httptest.NewRequest(http.MethodPost, "/projects/1/archive", strings.NewReader(archAdminForm.Encode()))
	reqArchOK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqArchOK.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recArchOK := httptest.NewRecorder()
	router.ServeHTTP(recArchOK, reqArchOK)
	if pRepo.items[0].Status != "Archived" {
		t.Fatalf("expected project status 'Archived', got %q", pRepo.items[0].Status)
	}

	// Admin can restore archived project back to Active.
	reqRestOK := httptest.NewRequest(http.MethodPost, "/projects/1/restore", strings.NewReader(archAdminForm.Encode()))
	reqRestOK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRestOK.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	router.ServeHTTP(httptest.NewRecorder(), reqRestOK)
	if pRepo.items[0].Status != "Active" {
		t.Fatalf("expected restored project status 'Active', got %q", pRepo.items[0].Status)
	}

	reqDeleteOK := httptest.NewRequest(http.MethodPost, "/projects/1/delete", strings.NewReader(archAdminForm.Encode()))
	reqDeleteOK.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDeleteOK.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDeleteOK := httptest.NewRecorder()
	router.ServeHTTP(recDeleteOK, reqDeleteOK)
	if recDeleteOK.Code != http.StatusSeeOther || len(pRepo.items) != 0 {
		t.Fatalf("expected project to be deleted and redirected, got status %d and %d projects", recDeleteOK.Code, len(pRepo.items))
	}
}

func TestLibraryCRUDVersioningAndPermissions(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// QA engineer cannot create a test case -> 403.
	engForm := url.Values{
		"title":           {"Create workspace"},
		"category_id":     {"1"},
		"priority":        {"High"},
		"status":          {"Draft"},
		"steps":           {"Open menu\nClick create"},
		"expected_result": {"Workspace opens"},
		"csrf_token":      {"eng-csrf"},
	}
	reqEngCreate := httptest.NewRequest(http.MethodPost, "/library", strings.NewReader(engForm.Encode()))
	reqEngCreate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqEngCreate.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recEngCreate := httptest.NewRecorder()
	router.ServeHTTP(recEngCreate, reqEngCreate)
	if recEngCreate.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for qa_engineer creating test case, got %d", recEngCreate.Code)
	}

	// Admin creates a test case -> v1.
	adminForm := url.Values{
		"title":           {"Create workspace"},
		"description":     {"Verify workspace creation"},
		"category_id":     {"1"},
		"module":          {"Workspaces"},
		"priority":        {"High"},
		"status":          {"Approved"},
		"steps":           {"Open menu\nClick create"},
		"expected_result": {"Workspace opens"},
		"csrf_token":      {"admin-csrf"},
	}
	reqCreate := httptest.NewRequest(http.MethodPost, "/library", strings.NewReader(adminForm.Encode()))
	reqCreate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqCreate.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusSeeOther && recCreate.Code != http.StatusOK {
		t.Fatalf("expected redirect or 200 after test case creation, got %d", recCreate.Code)
	}

	// QA engineer can view the library and detail page -> 200.
	reqList := httptest.NewRequest(http.MethodGet, "/library", nil)
	reqList.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recList := httptest.NewRecorder()
	router.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), "Create workspace") {
		t.Fatalf("expected 200 with test case in library, got %d", recList.Code)
	}

	// Admin revises test case -> creates v2 while preserving v1.
	updateForm := url.Values{
		"code":            {"TC-2049"},
		"title":           {"Create workspace (revised)"},
		"description":     {"Updated description"},
		"category_id":     {"1"},
		"module":          {"Workspaces"},
		"priority":        {"Critical"},
		"status":          {"Approved"},
		"steps":           {"Open menu\nClick create\nVerify redirect"},
		"expected_result": {"Workspace opens and persists"},
		"csrf_token":      {"admin-csrf"},
	}
	reqUpdate := httptest.NewRequest(http.MethodPost, "/library/1/update", strings.NewReader(updateForm.Encode()))
	reqUpdate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqUpdate.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recUpdate := httptest.NewRecorder()
	router.ServeHTTP(recUpdate, reqUpdate)
	if recUpdate.Code != http.StatusSeeOther && recUpdate.Code != http.StatusOK {
		t.Fatalf("expected redirect or 200 after revision, got %d", recUpdate.Code)
	}
	reqUpdatedDetail := httptest.NewRequest(http.MethodGet, "/library/1", nil)
	reqUpdatedDetail.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recUpdatedDetail := httptest.NewRecorder()
	router.ServeHTTP(recUpdatedDetail, reqUpdatedDetail)
	if recUpdatedDetail.Code != http.StatusOK || !strings.Contains(recUpdatedDetail.Body.String(), `value="TC-2049"`) {
		t.Fatalf("expected revised code in the test case detail, got %d", recUpdatedDetail.Code)
	}

	// Viewing ?version=1 still shows the original v1 title.
	reqV1 := httptest.NewRequest(http.MethodGet, "/library/1?version=1", nil)
	reqV1.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recV1 := httptest.NewRecorder()
	router.ServeHTTP(recV1, reqV1)
	if recV1.Code != http.StatusOK || !strings.Contains(recV1.Body.String(), "Viewing historical") || !strings.Contains(recV1.Body.String(), "Specification · v1") {
		t.Fatalf("expected historical v1 view, got %d", recV1.Code)
	}

	// Admin archives the test case.
	archForm := url.Values{"csrf_token": {"admin-csrf"}}
	reqArch := httptest.NewRequest(http.MethodPost, "/library/1/archive", strings.NewReader(archForm.Encode()))
	reqArch.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqArch.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recArch := httptest.NewRecorder()
	router.ServeHTTP(recArch, reqArch)
	if recArch.Code != http.StatusSeeOther && recArch.Code != http.StatusOK {
		t.Fatalf("expected redirect or 200 after archive, got %d", recArch.Code)
	}

	// Archived test case still preserves its versions.
	reqDetail := httptest.NewRequest(http.MethodGet, "/library/1", nil)
	reqDetail.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDetail := httptest.NewRecorder()
	router.ServeHTTP(recDetail, reqDetail)
	if recDetail.Code != http.StatusOK || !strings.Contains(recDetail.Body.String(), "Archived") || !strings.Contains(recDetail.Body.String(), "v2") || !strings.Contains(recDetail.Body.String(), "v1") {
		t.Fatalf("expected archived test case with v1 and v2 preserved, got %d", recDetail.Code)
	}
}

func TestExecutionsWorkflowAndPermissions(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// Admin creates a testing instance.
	instForm := url.Values{
		"project_id":    {"1"},
		"name":          {"Sprint 24 · Regression"},
		"build_version": {"2.18.0-rc.3"},
		"environment":   {"Staging"},
		"csrf_token":    {"admin-csrf"},
	}
	reqInst := httptest.NewRequest(http.MethodPost, "/executions", strings.NewReader(instForm.Encode()))
	reqInst.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqInst.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recInst := httptest.NewRecorder()
	router.ServeHTTP(recInst, reqInst)
	if recInst.Code != http.StatusSeeOther && recInst.Code != http.StatusOK {
		t.Fatalf("expected instance creation to succeed, got %d", recInst.Code)
	}

	// Library case search preserves text, category, and not-already-added filters.
	reqSearch := httptest.NewRequest(http.MethodGet, "/executions/1/library-search?q=Login&category_id=2&available_only=true", nil)
	reqSearch.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recSearch := httptest.NewRecorder()
	router.ServeHTTP(recSearch, reqSearch)
	if recSearch.Code != http.StatusOK {
		t.Fatalf("expected filtered library search to succeed, got %d", recSearch.Code)
	}
	reqInstanceView := httptest.NewRequest(http.MethodGet, "/executions/1", nil)
	reqInstanceView.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recInstanceView := httptest.NewRecorder()
	router.ServeHTTP(recInstanceView, reqInstanceView)
	if recInstanceView.Code != http.StatusOK ||
		!strings.Contains(recInstanceView.Body.String(), "All categories") ||
		!strings.Contains(recInstanceView.Body.String(), "Not in this execution") {
		t.Fatalf("expected category and availability filters in the add-cases modal, got %d", recInstanceView.Code)
	}

	// Non-member QA engineer gets 403 on /executions/1.
	reqEngDenied := httptest.NewRequest(http.MethodGet, "/executions/1", nil)
	reqEngDenied.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recEngDenied := httptest.NewRecorder()
	router.ServeHTTP(recEngDenied, reqEngDenied)
	if recEngDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member on /executions/1, got %d", recEngDenied.Code)
	}

	// Admin adds QA engineer (user 2) to project 1 and assigns TC-2048 to them in instance 1.
	memForm := url.Values{"user_id": {"2"}, "project_role": {"qa_engineer"}, "csrf_token": {"admin-csrf"}}
	reqMem := httptest.NewRequest(http.MethodPost, "/projects/1/members", strings.NewReader(memForm.Encode()))
	reqMem.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqMem.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	router.ServeHTTP(httptest.NewRecorder(), reqMem)

	addCaseForm := url.Values{"test_case_ids": {"1"}, "assignee_id": {"2"}, "csrf_token": {"admin-csrf"}}
	reqAddCase := httptest.NewRequest(http.MethodPost, "/executions/1/cases", strings.NewReader(addCaseForm.Encode()))
	reqAddCase.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAddCase.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAddCase := httptest.NewRecorder()
	router.ServeHTTP(recAddCase, reqAddCase)
	if recAddCase.Code != http.StatusSeeOther && recAddCase.Code != http.StatusOK {
		t.Fatalf("expected AddCases to succeed, got %d", recAddCase.Code)
	}

	// QA engineer cannot transition instance status -> 403.
	transForm := url.Values{"action": {"start"}, "csrf_token": {"eng-csrf"}}
	reqTrans := httptest.NewRequest(http.MethodPost, "/executions/1/transition", strings.NewReader(transForm.Encode()))
	reqTrans.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqTrans.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recTrans := httptest.NewRecorder()
	router.ServeHTTP(recTrans, reqTrans)
	if recTrans.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for qa_engineer transitioning instance, got %d", recTrans.Code)
	}

	// Actual result remains required when execution notes are optional.
	badRunForm := url.Values{"status": {"Passed"}, "csrf_token": {"eng-csrf"}}
	reqBadRun := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/run", strings.NewReader(badRunForm.Encode()))
	reqBadRun.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqBadRun.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recBadRun := httptest.NewRecorder()
	router.ServeHTTP(recBadRun, reqBadRun)
	if !strings.Contains(recBadRun.Body.String(), "Actual result is required.") {
		t.Fatalf("expected validation error when actual_result is missing")
	}

	// Execution can be recorded without notes.
	noNotesForm := url.Values{"status": {"In progress"}, "actual_result": {"Started"}, "csrf_token": {"eng-csrf"}}
	reqNoNotes := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/run", strings.NewReader(noNotesForm.Encode()))
	reqNoNotes.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNoNotes.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recNoNotes := httptest.NewRecorder()
	router.ServeHTTP(recNoNotes, reqNoNotes)
	if recNoNotes.Code != http.StatusSeeOther && recNoNotes.Code != http.StatusOK {
		t.Fatalf("expected execution without notes to succeed, got %d", recNoNotes.Code)
	}

	// QA engineer records another attempt (In progress) and a failed run with evidence.
	run1Form := url.Values{"status": {"In progress"}, "actual_result": {"Started"}, "notes": {"Testing on Staging"}, "csrf_token": {"eng-csrf"}}
	reqRun1 := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/run", strings.NewReader(run1Form.Encode()))
	reqRun1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRun1.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recRun1 := httptest.NewRecorder()
	router.ServeHTTP(recRun1, reqRun1)
	if recRun1.Code != http.StatusSeeOther && recRun1.Code != http.StatusOK {
		t.Fatalf("expected first execution run to succeed, got %d", recRun1.Code)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf_token", "eng-csrf")
	_ = mw.WriteField("status", "Failed")
	_ = mw.WriteField("actual_result", "Button stayed disabled")
	_ = mw.WriteField("notes", "Reproduced on Chrome")
	fw, _ := mw.CreateFormFile("evidence", "error.log")
	_, _ = fw.Write([]byte("console error: disabled state"))
	_ = mw.Close()

	reqRun2 := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/run", &body)
	reqRun2.Header.Set("Content-Type", mw.FormDataContentType())
	reqRun2.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recRun2 := httptest.NewRecorder()
	router.ServeHTTP(recRun2, reqRun2)
	if recRun2.Code != http.StatusSeeOther && recRun2.Code != http.StatusOK {
		t.Fatalf("expected second execution run with evidence to succeed, got %d", recRun2.Code)
	}

	// Verify both historical executions and evidence link appear on the run page.
	reqHist := httptest.NewRequest(http.MethodGet, "/executions/1/cases/1", nil)
	reqHist.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recHist := httptest.NewRecorder()
	router.ServeHTTP(recHist, reqHist)
	if recHist.Code != http.StatusOK || !strings.Contains(recHist.Body.String(), "In progress") || !strings.Contains(recHist.Body.String(), "Failed") || !strings.Contains(recHist.Body.String(), "error.log") {
		t.Fatalf("expected execution history with both runs and evidence, got %d", recHist.Code)
	}

	reqRunPage := httptest.NewRequest(http.MethodGet, "/executions/1/cases/1", nil)
	reqRunPage.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recRunPage := httptest.NewRecorder()
	router.ServeHTTP(recRunPage, reqRunPage)
	if !strings.Contains(recRunPage.Body.String(), `data-status-value="Not applicable"`) {
		t.Fatal("expected Not applicable execution status option")
	}
	runPageBody := recRunPage.Body.String()
	if !strings.Contains(runPageBody, `data-status-value="Not run"`) ||
		!strings.Contains(runPageBody, `data-status-class="v-badge-neutral"`) ||
		!strings.Contains(runPageBody, `data-status-value="Not applicable"`) ||
		!strings.Contains(runPageBody, `data-status-class="v-badge-na"`) {
		t.Fatal("expected distinct color classes for Not run and Not applicable statuses")
	}
	if !strings.Contains(runPageBody, `name="body"`) {
		t.Fatal("expected non-viewer QA engineer to see the execution comment form")
	}
	executionComment := url.Values{"body": {"Retested the latest build."}, "csrf_token": {"eng-csrf"}}
	reqExecutionComment := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/comments", strings.NewReader(executionComment.Encode()))
	reqExecutionComment.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqExecutionComment.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recExecutionComment := httptest.NewRecorder()
	router.ServeHTTP(recExecutionComment, reqExecutionComment)
	if recExecutionComment.Code != http.StatusSeeOther {
		t.Fatalf("expected QA engineer comment to succeed, got %d", recExecutionComment.Code)
	}
	reqCommentedRun := httptest.NewRequest(http.MethodGet, "/executions/1/cases/1", nil)
	reqCommentedRun.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recCommentedRun := httptest.NewRecorder()
	router.ServeHTTP(recCommentedRun, reqCommentedRun)
	if !strings.Contains(recCommentedRun.Body.String(), "Retested the latest build.") {
		t.Fatal("expected execution comment to render after posting")
	}
	viewerExecutionComment := url.Values{"body": {"Viewer should not post."}, "csrf_token": {"viewer-csrf"}}
	reqViewerExecutionComment := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/comments", strings.NewReader(viewerExecutionComment.Encode()))
	reqViewerExecutionComment.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqViewerExecutionComment.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "viewer-tok"})
	recViewerExecutionComment := httptest.NewRecorder()
	router.ServeHTTP(recViewerExecutionComment, reqViewerExecutionComment)
	if recViewerExecutionComment.Code != http.StatusForbidden {
		t.Fatalf("expected viewer execution comment to be forbidden, got %d", recViewerExecutionComment.Code)
	}
	notApplicableForm := url.Values{"status": {"Not applicable"}, "actual_result": {"Feature disabled in this build"}, "csrf_token": {"eng-csrf"}}
	reqNotApplicable := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/run", strings.NewReader(notApplicableForm.Encode()))
	reqNotApplicable.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNotApplicable.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recNotApplicable := httptest.NewRecorder()
	router.ServeHTTP(recNotApplicable, reqNotApplicable)
	if recNotApplicable.Code != http.StatusSeeOther && recNotApplicable.Code != http.StatusOK {
		t.Fatalf("expected Not applicable execution to succeed, got %d", recNotApplicable.Code)
	}

	// Authorized member can download evidence -> 200 with attachment header.
	reqDL := httptest.NewRequest(http.MethodGet, "/executions/evidence/1", nil)
	reqDL.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recDL := httptest.NewRecorder()
	router.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusOK || !strings.Contains(recDL.Header().Get("Content-Disposition"), "error.log") {
		t.Fatalf("expected 200 evidence download, got %d", recDL.Code)
	}

	// Removing an already-executed test case is blocked.
	remForm := url.Values{"csrf_token": {"admin-csrf"}}
	reqRem := httptest.NewRequest(http.MethodPost, "/executions/1/cases/1/remove", strings.NewReader(remForm.Encode()))
	reqRem.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRem.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recRem := httptest.NewRecorder()
	router.ServeHTTP(recRem, reqRem)
	if !strings.Contains(recRem.Body.String(), "cannot remove a test case that already has execution records") {
		t.Fatalf("expected ErrAlreadyExecuted message, got %d", recRem.Code)
	}
}

func TestDefectsAndReports(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// Non-member QA engineer cannot report a defect on project 1 -> 403.
	var badBody bytes.Buffer
	bmw := multipart.NewWriter(&badBody)
	_ = bmw.WriteField("csrf_token", "eng-csrf")
	_ = bmw.WriteField("project_id", "1")
	_ = bmw.WriteField("test_case_id", "1")
	_ = bmw.WriteField("title", "Unauthorized bug")
	_ = bmw.WriteField("severity", "High")
	_ = bmw.WriteField("priority", "P1")
	_ = bmw.Close()

	reqBad := httptest.NewRequest(http.MethodPost, "/defects", &badBody)
	reqBad.Header.Set("Content-Type", bmw.FormDataContentType())
	reqBad.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member reporting defect, got %d", recBad.Code)
	}

	// Admin reports a defect linked to failed execution + evidence.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf_token", "admin-csrf")
	_ = mw.WriteField("project_id", "1")
	_ = mw.WriteField("test_execution_id", "1")
	_ = mw.WriteField("test_case_id", "1")
	_ = mw.WriteField("title", "Invite button disabled")
	_ = mw.WriteField("severity", "Critical")
	_ = mw.WriteField("priority", "P1")
	fw, _ := mw.CreateFormFile("evidence", "bug.png")
	_, _ = fw.Write([]byte("fake-png-bytes"))
	_ = mw.Close()

	reqCreate := httptest.NewRequest(http.MethodPost, "/defects", &body)
	reqCreate.Header.Set("Content-Type", mw.FormDataContentType())
	reqCreate.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusSeeOther && recCreate.Code != http.StatusOK {
		t.Fatalf("expected defect creation to succeed, got %d", recCreate.Code)
	}

	// Admin views defect detail and downloads evidence.
	reqDetail := httptest.NewRequest(http.MethodGet, "/defects/1", nil)
	reqDetail.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDetail := httptest.NewRecorder()
	router.ServeHTTP(recDetail, reqDetail)
	if recDetail.Code != http.StatusOK || !strings.Contains(recDetail.Body.String(), "BUG-462") || !strings.Contains(recDetail.Body.String(), "bug.png") {
		t.Fatalf("expected defect detail with BUG-462 and bug.png, got %d", recDetail.Code)
	}
	if !strings.Contains(recDetail.Body.String(), `data-mention-name="QA Engineer"`) ||
		!strings.Contains(recDetail.Body.String(), `value="all" data-mention-name="all"`) {
		t.Fatal("expected defect discussion to offer project teammates for mentions")
	}
	defectComment := url.Values{
		"body":        {"Fix verified on staging. @QA Engineer"},
		"mention_ids": {"2"},
		"csrf_token":  {"admin-csrf"},
	}
	reqDefectComment := httptest.NewRequest(http.MethodPost, "/defects/1/comments", strings.NewReader(defectComment.Encode()))
	reqDefectComment.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDefectComment.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDefectComment := httptest.NewRecorder()
	router.ServeHTTP(recDefectComment, reqDefectComment)
	if recDefectComment.Code != http.StatusSeeOther {
		t.Fatalf("expected defect comment to succeed, got %d", recDefectComment.Code)
	}
	defectAllComment := url.Values{
		"body":        {"Please review this update. @all"},
		"mention_ids": {"all"},
		"csrf_token":  {"admin-csrf"},
	}
	reqDefectAllComment := httptest.NewRequest(http.MethodPost, "/defects/1/comments", strings.NewReader(defectAllComment.Encode()))
	reqDefectAllComment.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDefectAllComment.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDefectAllComment := httptest.NewRecorder()
	router.ServeHTTP(recDefectAllComment, reqDefectAllComment)
	if recDefectAllComment.Code != http.StatusSeeOther {
		t.Fatalf("expected @all defect comment to succeed, got %d", recDefectAllComment.Code)
	}
	reqCommentedDefect := httptest.NewRequest(http.MethodGet, "/defects/1", nil)
	reqCommentedDefect.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recCommentedDefect := httptest.NewRecorder()
	router.ServeHTTP(recCommentedDefect, reqCommentedDefect)
	if !strings.Contains(recCommentedDefect.Body.String(), "Fix verified on staging. @QA Engineer") {
		t.Fatal("expected defect comment to render after posting")
	}
	reqNotifications := httptest.NewRequest(http.MethodGet, "/notifications", nil)
	reqNotifications.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recNotifications := httptest.NewRecorder()
	router.ServeHTTP(recNotifications, reqNotifications)
	if recNotifications.Code != http.StatusOK ||
		!strings.Contains(recNotifications.Body.String(), "Admin User mentioned you") ||
		!strings.Contains(recNotifications.Body.String(), "Please review this update. @all") {
		t.Fatalf("expected mention notification for tagged user, got %d", recNotifications.Code)
	}
	openNotification := url.Values{"csrf_token": {"eng-csrf"}}
	reqOpenNotification := httptest.NewRequest(http.MethodPost, "/notifications/1/open", strings.NewReader(openNotification.Encode()))
	reqOpenNotification.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOpenNotification.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recOpenNotification := httptest.NewRecorder()
	router.ServeHTTP(recOpenNotification, reqOpenNotification)
	if recOpenNotification.Code != http.StatusSeeOther || recOpenNotification.Header().Get("Location") != "/defects/1" {
		t.Fatalf("expected notification to mark read and open defect discussion, got %d", recOpenNotification.Code)
	}
	openAllNotification := url.Values{"csrf_token": {"eng-csrf"}}
	reqOpenAllNotification := httptest.NewRequest(http.MethodPost, "/notifications/2/open", strings.NewReader(openAllNotification.Encode()))
	reqOpenAllNotification.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqOpenAllNotification.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recOpenAllNotification := httptest.NewRecorder()
	router.ServeHTTP(recOpenAllNotification, reqOpenAllNotification)
	if recOpenAllNotification.Code != http.StatusSeeOther {
		t.Fatalf("expected @all notification to open, got %d", recOpenAllNotification.Code)
	}
	reqReadNotifications := httptest.NewRequest(http.MethodGet, "/notifications", nil)
	reqReadNotifications.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recReadNotifications := httptest.NewRecorder()
	router.ServeHTTP(recReadNotifications, reqReadNotifications)
	if !strings.Contains(recReadNotifications.Body.String(), `data-unread-count="0"`) {
		t.Fatal("expected opened mention notification to be marked read")
	}
	viewerDefectComment := url.Values{"body": {"Viewer should not post."}, "csrf_token": {"viewer-csrf"}}
	reqViewerDefectComment := httptest.NewRequest(http.MethodPost, "/defects/1/comments", strings.NewReader(viewerDefectComment.Encode()))
	reqViewerDefectComment.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqViewerDefectComment.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "viewer-tok"})
	recViewerDefectComment := httptest.NewRecorder()
	router.ServeHTTP(recViewerDefectComment, reqViewerDefectComment)
	if recViewerDefectComment.Code != http.StatusForbidden {
		t.Fatalf("expected viewer defect comment to be forbidden, got %d", recViewerDefectComment.Code)
	}

	reqDL := httptest.NewRequest(http.MethodGet, "/defects/evidence/1", nil)
	reqDL.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDL := httptest.NewRecorder()
	router.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusOK || !strings.Contains(recDL.Header().Get("Content-Disposition"), "bug.png") {
		t.Fatalf("expected 200 defect evidence download, got %d", recDL.Code)
	}

	// Update defect status to Resolved.
	upForm := url.Values{
		"title":      {"Invite button disabled"},
		"severity":   {"Critical"},
		"priority":   {"P1"},
		"status":     {"Resolved"},
		"csrf_token": {"admin-csrf"},
	}
	reqUp := httptest.NewRequest(http.MethodPost, "/defects/1/update", strings.NewReader(upForm.Encode()))
	reqUp.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqUp.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recUp := httptest.NewRecorder()
	router.ServeHTTP(recUp, reqUp)
	if recUp.Code != http.StatusSeeOther && recUp.Code != http.StatusOK {
		t.Fatalf("expected defect update to succeed, got %d", recUp.Code)
	}

	// Reports page renders live summary data.
	reqRep := httptest.NewRequest(http.MethodGet, "/reports", nil)
	reqRep.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recRep := httptest.NewRecorder()
	router.ServeHTTP(recRep, reqRep)
	if recRep.Code != http.StatusOK || !strings.Contains(recRep.Body.String(), "Project-wise testing summary") || !strings.Contains(recRep.Body.String(), "TaskHub") {
		t.Fatalf("expected 200 reports page with TaskHub summary, got %d", recRep.Code)
	}
}

func TestAllNavigationRoutesAndReleaseRedirect(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	routes := []string{"/", "/projects", "/library", "/executions", "/defects", "/traceability", "/releases", "/reports", "/users"}
	for _, path := range routes {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("expected 200 for %s, got %d", path, rec.Code)
		}
		if path != "/" && !strings.Contains(rec.Body.String(), `hx-replace-url="true"`) {
			t.Errorf("expected %s filter state to be reflected in the URL", path)
		}
	}

	reqLegacy := httptest.NewRequest(http.MethodGet, "/release", nil)
	reqLegacy.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recLegacy := httptest.NewRecorder()
	router.ServeHTTP(recLegacy, reqLegacy)
	if recLegacy.Code != http.StatusFound || recLegacy.Header().Get("Location") != "/releases" {
		t.Errorf("expected 302 -> /releases for /release, got %d (%s)", recLegacy.Code, recLegacy.Header().Get("Location"))
	}
}

func TestTraceabilityAndReleaseReadiness(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// Admin creates requirement REQ-101 without linked cases -> Uncovered.
	reqForm := url.Values{
		"project_id":  {"1"},
		"title":       {"Workspace creation"},
		"description": {"Users can create workspaces"},
		"priority":    {"High"},
		"status":      {"Active"},
		"csrf_token":  {"admin-csrf"},
	}
	reqCreate := httptest.NewRequest(http.MethodPost, "/traceability", strings.NewReader(reqForm.Encode()))
	reqCreate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqCreate.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusSeeOther && recCreate.Code != http.StatusOK {
		t.Fatalf("expected requirement creation to succeed, got %d", recCreate.Code)
	}

	// Non-member QA engineer gets 403 on /traceability/1.
	reqDenied := httptest.NewRequest(http.MethodGet, "/traceability/1", nil)
	reqDenied.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recDenied := httptest.NewRecorder()
	router.ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member on /traceability/1, got %d", recDenied.Code)
	}

	// Admin links TC-2048 -> Covered.
	linkForm := url.Values{"test_case_ids": {"1"}, "csrf_token": {"admin-csrf"}}
	reqLink := httptest.NewRequest(http.MethodPost, "/traceability/1/cases", strings.NewReader(linkForm.Encode()))
	reqLink.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqLink.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	router.ServeHTTP(httptest.NewRecorder(), reqLink)

	reqView := httptest.NewRequest(http.MethodGet, "/traceability/1", nil)
	reqView.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recView := httptest.NewRecorder()
	router.ServeHTTP(recView, reqView)
	if recView.Code != http.StatusOK || !strings.Contains(recView.Body.String(), "Covered") || !strings.Contains(recView.Body.String(), "TC-2048") {
		t.Fatalf("expected Covered requirement with TC-2048, got %d", recView.Code)
	}

	// Admin creates release assessment with 0 instances -> Blocked.
	relForm := url.Values{"project_id": {"1"}, "version": {"2.18.0-rc.3"}, "title": {"RC3"}, "csrf_token": {"admin-csrf"}}
	reqRel := httptest.NewRequest(http.MethodPost, "/releases", strings.NewReader(relForm.Encode()))
	reqRel.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRel.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	router.ServeHTTP(httptest.NewRecorder(), reqRel)

	reqRelView := httptest.NewRequest(http.MethodGet, "/releases/1", nil)
	reqRelView.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recRelView := httptest.NewRecorder()
	router.ServeHTTP(recRelView, reqRelView)
	if recRelView.Code != http.StatusOK || !strings.Contains(recRelView.Body.String(), "Blocked") {
		t.Fatalf("expected Blocked release assessment, got %d", recRelView.Code)
	}

	// Verify transparent EvaluateReadiness rules directly.
	readyRel := releases.Release{InstanceCount: 1, TotalCases: 5, Passed: 5}
	releases.EvaluateReadiness(&readyRel)
	if readyRel.Readiness != "Ready" || readyRel.CompletionPct != 100 {
		t.Fatalf("expected Ready at 100%%, got %s (%d%%)", readyRel.Readiness, readyRel.CompletionPct)
	}

	notApplicableRel := releases.Release{InstanceCount: 1, NotApplicable: 2}
	releases.EvaluateReadiness(&notApplicableRel)
	if notApplicableRel.Readiness != "Ready" || notApplicableRel.CompletionPct != 100 {
		t.Fatalf("expected Not applicable cases to be excluded from release completion, got %s (%d%%)", notApplicableRel.Readiness, notApplicableRel.CompletionPct)
	}

	critDefectRel := releases.Release{InstanceCount: 1, TotalCases: 5, Passed: 5, Defects: releases.DefectCounts{Critical: 1}}
	releases.EvaluateReadiness(&critDefectRel)
	if critDefectRel.Readiness != "Blocked" {
		t.Fatalf("expected Blocked when Critical defect open, got %s", critDefectRel.Readiness)
	}
}

func TestExcelImportPermissionsAndValidation(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// QA engineer cannot access /import -> 403.
	reqEng := httptest.NewRequest(http.MethodGet, "/import", nil)
	reqEng.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "eng-tok"})
	recEng := httptest.NewRecorder()
	router.ServeHTTP(recEng, reqEng)
	if recEng.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for qa_engineer on /import, got %d", recEng.Code)
	}

	// Admin can access /import -> 200.
	reqAdmin := httptest.NewRequest(http.MethodGet, "/import", nil)
	reqAdmin.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAdmin := httptest.NewRecorder()
	router.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK || !strings.Contains(recAdmin.Body.String(), "Bulk import") {
		t.Fatalf("expected 200 on /import, got %d", recAdmin.Code)
	}

	// Sample CSV download works.
	reqSample := httptest.NewRequest(http.MethodGet, "/import/sample/test-cases.csv", nil)
	reqSample.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recSample := httptest.NewRecorder()
	router.ServeHTTP(recSample, reqSample)
	if recSample.Code != http.StatusOK || !strings.Contains(recSample.Body.String(), "TC-3001") {
		t.Fatalf("expected 200 sample CSV, got %d", recSample.Code)
	}

	// Uploading a non-.xlsx file is rejected with 422.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf_token", "admin-csrf")
	_ = mw.WriteField("project_id", "1")
	fw, _ := mw.CreateFormFile("workbook", "bad.csv")
	_, _ = fw.Write([]byte("a,b,c"))
	_ = mw.Close()

	reqBad := httptest.NewRequest(http.MethodPost, "/import", &body)
	reqBad.Header.Set("Content-Type", mw.FormDataContentType())
	reqBad.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for non-.xlsx upload, got %d", recBad.Code)
	}
}

func TestProjectTestCasesAutoPopulateInstance(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// 0. Create a library test case and verify GET /projects/1 renders the modal cleanly.
	libForm := url.Values{
		"csrf_token":      {"admin-csrf"},
		"category_id":     {"1"},
		"title":           {"Verify login flow"},
		"priority":        {"High"},
		"status":          {"Active"},
		"steps":           {"1. Open login\n2. Submit"},
		"expected_result": {"User is signed in"},
	}
	reqLib := httptest.NewRequest(http.MethodPost, "/library", strings.NewReader(libForm.Encode()))
	reqLib.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqLib.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recLib := httptest.NewRecorder()
	router.ServeHTTP(recLib, reqLib)
	if recLib.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating library case, got %d", recLib.Code)
	}

	reqProj := httptest.NewRequest(http.MethodGet, "/projects/1", nil)
	reqProj.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recProj := httptest.NewRecorder()
	router.ServeHTTP(recProj, reqProj)
	if recProj.Code != http.StatusOK || !strings.Contains(recProj.Body.String(), "TC-2048") {
		t.Fatalf("expected 200 on GET /projects/1 with library case modal, got %d", recProj.Code)
	}

	// 1. Select test case 1 for project 1.
	form := url.Values{
		"csrf_token":    {"admin-csrf"},
		"test_case_ids": {"1"},
	}
	reqAdd := httptest.NewRequest(http.MethodPost, "/projects/1/test-cases", strings.NewReader(form.Encode()))
	reqAdd.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAdd.Header.Set("HX-Request", "true")
	reqAdd.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAdd := httptest.NewRecorder()
	router.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK || !strings.Contains(recAdd.Body.String(), "TC-1") {
		t.Fatalf("expected 200 with TC-1 assigned to project, got %d", recAdd.Code)
	}

	// 2. Create a new testing instance for project 1.
	instForm := url.Values{
		"csrf_token":    {"admin-csrf"},
		"project_id":    {"1"},
		"name":          {"Sprint 2 Smoke"},
		"build_version": {"1.1.0-rc.1"},
		"environment":   {"Staging"},
	}
	reqInst := httptest.NewRequest(http.MethodPost, "/executions", strings.NewReader(instForm.Encode()))
	reqInst.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqInst.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recInst := httptest.NewRecorder()
	router.ServeHTTP(recInst, reqInst)
	if recInst.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect after creating instance, got %d", recInst.Code)
	}
	loc := recInst.Header().Get("Location")
	if !strings.HasPrefix(loc, "/executions/") {
		t.Fatalf("unexpected redirect location %q", loc)
	}

	// 3. Open the new instance and verify TC-1 is present in plain Not run state.
	reqShow := httptest.NewRequest(http.MethodGet, loc, nil)
	reqShow.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recShow := httptest.NewRecorder()
	router.ServeHTTP(recShow, reqShow)
	if recShow.Code != http.StatusOK {
		t.Fatalf("expected 200 on %s, got %d", loc, recShow.Code)
	}
	body := recShow.Body.String()
	if !strings.Contains(body, "TC-1") || !strings.Contains(body, "Not run") {
		t.Fatalf("expected new instance to auto-populate TC-1 in Not run state")
	}

	// 3b. Create a category-filtered instance (Unit only -> category_ids=2), which should NOT include Functional TC-1.
	unitForm := url.Values{
		"csrf_token":    {"admin-csrf"},
		"project_id":    {"1"},
		"name":          {"Unit Only Cycle"},
		"build_version": {"1.1.0-rc.2"},
		"environment":   {"CI"},
		"category_ids":  {"2"},
	}
	reqUnit := httptest.NewRequest(http.MethodPost, "/executions", strings.NewReader(unitForm.Encode()))
	reqUnit.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqUnit.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recUnit := httptest.NewRecorder()
	router.ServeHTTP(recUnit, reqUnit)
	if recUnit.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect creating unit-only instance, got %d", recUnit.Code)
	}
	reqUnitShow := httptest.NewRequest(http.MethodGet, recUnit.Header().Get("Location"), nil)
	reqUnitShow.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recUnitShow := httptest.NewRecorder()
	router.ServeHTTP(recUnitShow, reqUnitShow)
	if recUnitShow.Code != http.StatusOK || strings.Contains(recUnitShow.Body.String(), "TC-1") {
		t.Fatalf("expected unit-only instance to exclude Functional TC-1")
	}

	// 4. Remove TC-1 from project 1.
	remForm := url.Values{"csrf_token": {"admin-csrf"}}
	reqRem := httptest.NewRequest(http.MethodPost, "/projects/1/test-cases/1/remove", strings.NewReader(remForm.Encode()))
	reqRem.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqRem.Header.Set("HX-Request", "true")
	reqRem.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recRem := httptest.NewRecorder()
	router.ServeHTTP(recRem, reqRem)
	if recRem.Code != http.StatusOK {
		t.Fatalf("expected 200 removing test case from project, got %d", recRem.Code)
	}
}

func TestExecutionCasePrevNextNavigation(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// Assign two test cases to project 1, then create an instance.
	addForm := url.Values{
		"csrf_token":    {"admin-csrf"},
		"test_case_ids": {"1", "2"},
	}
	reqAdd := httptest.NewRequest(http.MethodPost, "/projects/1/test-cases", strings.NewReader(addForm.Encode()))
	reqAdd.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAdd.Header.Set("HX-Request", "true")
	reqAdd.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAdd := httptest.NewRecorder()
	router.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK {
		t.Fatalf("expected 200 adding project cases, got %d", recAdd.Code)
	}

	instForm := url.Values{
		"csrf_token":  {"admin-csrf"},
		"project_id":  {"1"},
		"name":        {"Nav Cycle"},
		"environment": {"Staging"},
	}
	reqInst := httptest.NewRequest(http.MethodPost, "/executions", strings.NewReader(instForm.Encode()))
	reqInst.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqInst.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recInst := httptest.NewRecorder()
	router.ServeHTTP(recInst, reqInst)
	if recInst.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating instance, got %d", recInst.Code)
	}
	instURL := recInst.Header().Get("Location")

	// First case (ID 100 in memExecutionRepo) should show Next link to 101.
	reqFirst := httptest.NewRequest(http.MethodGet, instURL+"/cases/100", nil)
	reqFirst.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recFirst := httptest.NewRecorder()
	router.ServeHTTP(recFirst, reqFirst)
	if recFirst.Code != http.StatusOK || !strings.Contains(recFirst.Body.String(), "next-case-link") || !strings.Contains(recFirst.Body.String(), instURL+"/cases/101") {
		t.Fatalf("expected next-case-link to %s/cases/101 on first case, got %d", instURL, recFirst.Code)
	}

	// Second case (ID 101) should show Prev link to 100.
	reqSecond := httptest.NewRequest(http.MethodGet, instURL+"/cases/101", nil)
	reqSecond.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recSecond := httptest.NewRecorder()
	router.ServeHTTP(recSecond, reqSecond)
	if recSecond.Code != http.StatusOK || !strings.Contains(recSecond.Body.String(), "prev-case-link") || !strings.Contains(recSecond.Body.String(), instURL+"/cases/100") {
		t.Fatalf("expected prev-case-link to %s/cases/100 on second case, got %d", instURL, recSecond.Code)
	}
}

func TestCategoryDeleteMigrateAndDefectLibraryCreation(t *testing.T) {
	router, _, _ := setupTestRouter(t, stubPinger{})

	// 1. Create a second category, then delete it migrating cases to category 1.
	catForm := url.Values{"csrf_token": {"admin-csrf"}, "name": {"Legacy"}}
	reqCat := httptest.NewRequest(http.MethodPost, "/library/categories", strings.NewReader(catForm.Encode()))
	reqCat.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqCat.Header.Set("HX-Request", "true")
	reqCat.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recCat := httptest.NewRecorder()
	router.ServeHTTP(recCat, reqCat)
	if recCat.Code != http.StatusOK {
		t.Fatalf("expected 200 creating category, got %d", recCat.Code)
	}

	delCatForm := url.Values{"csrf_token": {"admin-csrf"}, "migrate_to_category_id": {"1"}}
	reqDelCat := httptest.NewRequest(http.MethodPost, "/library/categories/2/delete", strings.NewReader(delCatForm.Encode()))
	reqDelCat.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDelCat.Header.Set("HX-Request", "true")
	reqDelCat.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recDelCat := httptest.NewRecorder()
	router.ServeHTTP(recDelCat, reqDelCat)
	if recDelCat.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting+migrating category, got %d", recDelCat.Code)
	}

	// 2. A defect can be reported without linking a test case.
	standaloneDef := url.Values{
		"csrf_token": {"admin-csrf"},
		"project_id": {"1"},
		"title":      {"Standalone defect"},
		"severity":   {"Medium"},
		"priority":   {"P2"},
	}
	reqStandaloneDef := httptest.NewRequest(http.MethodPost, "/defects", strings.NewReader(standaloneDef.Encode()))
	reqStandaloneDef.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqStandaloneDef.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recStandaloneDef := httptest.NewRecorder()
	router.ServeHTTP(recStandaloneDef, reqStandaloneDef)
	if recStandaloneDef.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating defect without test case, got %d", recStandaloneDef.Code)
	}

	// 3. Defect with new_test_case_title creates a library test case and links it.
	goodDef := url.Values{
		"csrf_token":                {"admin-csrf"},
		"project_id":                {"1"},
		"title":                     {"Checkout crash"},
		"severity":                  {"High"},
		"priority":                  {"P1"},
		"new_test_case_title":       {"Verify checkout flow"},
		"new_test_case_category_id": {"1"},
	}
	reqGoodDef := httptest.NewRequest(http.MethodPost, "/defects", strings.NewReader(goodDef.Encode()))
	reqGoodDef.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqGoodDef.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recGoodDef := httptest.NewRecorder()
	router.ServeHTTP(recGoodDef, reqGoodDef)
	if recGoodDef.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 creating defect with new test case, got %d", recGoodDef.Code)
	}

	// 4. Traceability auto-link endpoint succeeds.
	autoForm := url.Values{"csrf_token": {"admin-csrf"}, "project_id": {"1"}}
	reqAuto := httptest.NewRequest(http.MethodPost, "/traceability/auto-link", strings.NewReader(autoForm.Encode()))
	reqAuto.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAuto.Header.Set("HX-Request", "true")
	reqAuto.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recAuto := httptest.NewRecorder()
	router.ServeHTTP(recAuto, reqAuto)
	if recAuto.Code != http.StatusOK {
		t.Fatalf("expected 200 on /traceability/auto-link, got %d", recAuto.Code)
	}
}

func TestBasePathVeritySlug(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Clean(filepath.Join(wd, "..", "..")))

	renderer, err := web.NewRenderer("web/templates")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}
	authStore := &memSessionStore{
		users: map[string]*auth.SessionUser{
			"admin-tok": {ID: 1, Email: "admin@verity.qa", FullName: "Admin User", Role: "admin", IsActive: true, Initials: "AU", CSRFToken: "admin-csrf"},
		},
	}
	uRepo := &memUserRepo{list: []users.User{{ID: 1, Email: "admin@verity.qa", FullName: "Admin User", Role: "admin", IsActive: true, Initials: "AU"}}}
	pRepo := &memProjectRepo{
		items:   []projects.Project{{ID: 1, Code: "PRJ-001", Name: "TaskHub", Status: "Active", OwnerID: 1, OwnerName: "Admin User", Initials: "TH", UpdatedAt: time.Now()}},
		members: map[int64][]projects.Member{1: {{ProjectID: 1, UserID: 1, FullName: "Admin User", ProjectRole: "project_owner"}}},
	}
	lRepo := &memLibraryRepo{cats: []library.Category{{ID: 1, Name: "Functional"}}, versions: make(map[int64][]library.Version)}
	eRepo := &memExecutionRepo{cases: make(map[int64][]executions.InstanceCase), history: make(map[int64][]executions.ExecutionRecord), evidence: make(map[int64]executions.EvidenceItem), projRepo: pRepo}
	dRepo := &memDefectRepo{evidence: make(map[int64][]executions.EvidenceItem), byEvID: make(map[int64]executions.EvidenceItem), projRepo: pRepo}
	tRepo := &memTraceRepo{linked: make(map[int64][]traceability.LinkedTestCase), projRepo: pRepo}
	rRepo := &memReleaseRepo{projRepo: pRepo}

	router := newRouter(AppDeps{
		BasePath:      "/verity",
		Renderer:      renderer,
		Pinger:        stubPinger{},
		AuthStore:     authStore,
		UserRepo:      uRepo,
		ProjectRepo:   pRepo,
		LibraryRepo:   lRepo,
		ExecutionRepo: eRepo,
		DefectRepo:    dRepo,
		TraceRepo:     tRepo,
		ReleaseRepo:   rRepo,
		ReportRepo:    stubReportRepo{},
		OverviewRepo:  stubOverviewRepo{},
	})

	// GET / redirects to /verity/
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	recRoot := httptest.NewRecorder()
	router.ServeHTTP(recRoot, reqRoot)
	if recRoot.Code != http.StatusFound || recRoot.Header().Get("Location") != "/verity/" {
		t.Fatalf("expected 302 -> /verity/, got %d %q", recRoot.Code, recRoot.Header().Get("Location"))
	}

	// GET /verity/login rewrites action and static URLs
	reqLogin := httptest.NewRequest(http.MethodGet, "/verity/login", nil)
	recLogin := httptest.NewRecorder()
	router.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK || !strings.Contains(recLogin.Body.String(), `action="/verity/login"`) {
		t.Fatalf("expected 200 with rewritten /verity/login action, got %d", recLogin.Code)
	}

	// GET /verity/ unauthenticated redirects to /verity/login
	reqUnauth := httptest.NewRequest(http.MethodGet, "/verity/", nil)
	recUnauth := httptest.NewRecorder()
	router.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusSeeOther || recUnauth.Header().Get("Location") != "/verity/login" {
		t.Fatalf("expected 303 -> /verity/login, got %d %q", recUnauth.Code, recUnauth.Header().Get("Location"))
	}

	// GET /verity/projects authenticated rewrites links and omits removed sidebar cards
	reqProj := httptest.NewRequest(http.MethodGet, "/verity/projects", nil)
	reqProj.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "admin-tok"})
	recProj := httptest.NewRecorder()
	router.ServeHTTP(recProj, reqProj)
	body := recProj.Body.String()
	if recProj.Code != http.StatusOK || !strings.Contains(body, `href="/verity/projects/1"`) {
		t.Fatalf("expected 200 with /verity/projects/1 link, got %d", recProj.Code)
	}
	if strings.Contains(body, "Quality operations workspace") || strings.Contains(body, "Review assessments") {
		t.Fatalf("expected removed sidebar items to be absent")
	}

	previewHTML := rewriteHTMLBasePath(`<button data-url="/executions/evidence/4">`, "/verity")
	if !strings.Contains(previewHTML, `data-url="/verity/executions/evidence/4"`) {
		t.Fatalf("expected evidence preview URL to include the base path, got %q", previewHTML)
	}
}
