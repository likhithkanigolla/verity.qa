package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"verity-qa/internal/auth"
	"verity-qa/internal/users"
)

var (
	ErrProjectNotFound = errors.New("project not found")
	ErrForbidden       = errors.New("you do not have permission to access or modify this project")
	ErrDuplicateCode   = errors.New("a project with this code already exists")
	ErrInvalidStatus   = errors.New("invalid project status")
	ErrInvalidRole     = errors.New("invalid project role")
	ErrOwnerRemoval    = errors.New("cannot remove the project owner; reassign ownership first")
)

var (
	ValidStatuses     = []string{"Active", "At risk", "On hold", "Completed", "Archived"}
	ValidProjectRoles = []string{"project_owner", "qa_lead", "qa_engineer", "developer", "viewer"}
)

// Project represents a software project in the QA portfolio.
type Project struct {
	ID            int64
	Code          string
	Name          string
	Description   string
	OwnerID       int64
	OwnerName     string
	OwnerInitials string
	OwnerTone     string
	Status              string
	TestCasesVisibility string
	Initials            string
	AvatarTone    string
	InstanceCount int
	MemberCount   int
	ArchivedAt    *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Member represents a user assigned to a project with a project-level role.
type Member struct {
	ProjectID   int64
	UserID      int64
	FullName    string
	Email       string
	Initials    string
	AvatarTone  string
	GlobalRole  string
	ProjectRole string
	AddedAt     time.Time
}

// AuditEntry represents a recent project audit log item.
type AuditEntry struct {
	ActorName string
	Action    string
	Summary   string
	CreatedAt time.Time
}

// ProjectTestCase represents a reusable library test case assigned to a project's test suite.
type ProjectTestCase struct {
	TestCaseID    int64
	Code          string
	Title         string
	CategoryName  string
	Priority      string
	VersionNumber int
	AddedAt       time.Time
}

// CreateInput holds fields for creating a project.
type CreateInput struct {
	Code                string
	Name                string
	Description         string
	OwnerID             int64
	Status              string
	TestCasesVisibility string
}

// UpdateInput holds fields for updating a project.
type UpdateInput struct {
	Name                string
	Description         string
	OwnerID             int64
	Status              string
	TestCasesVisibility string
}

// ProjectStats holds live execution, defect, and coverage KPIs for a project status page.
type ProjectStats struct {
	TotalInstances  int
	ActiveInstances int
	ApplicableCases int
	PassedCases     int
	FailedCases     int
	CompletionPct   int
	OpenDefects     int
	CriticalDefects int
	HighDefects     int
	TotalReqs       int
	CoveredReqs     int
	CoveragePct     int
}

// ProjectInstanceSummary represents a testing instance row on the project status page.
type ProjectInstanceSummary struct {
	ID            int64
	Name          string
	BuildVersion  string
	Environment   string
	Status        string
	TotalCases    int
	Passed        int
	Failed        int
	Blocked       int
	CompletionPct int
}

// Repository defines project persistence operations for handlers and tests.
type Repository interface {
	List(ctx context.Context, actor *auth.SessionUser, query, status, sortBy string) ([]Project, error)
	GetDetail(ctx context.Context, projectID int64, actor *auth.SessionUser) (Project, []Member, []AuditEntry, string, error)
	GetProjectDashboard(ctx context.Context, projectID int64) (ProjectStats, []ProjectInstanceSummary, error)
	Create(ctx context.Context, input CreateInput, actor *auth.SessionUser) (Project, error)
	Update(ctx context.Context, projectID int64, input UpdateInput, actor *auth.SessionUser) (Project, error)
	Archive(ctx context.Context, projectID int64, actor *auth.SessionUser) (Project, error)
	Restore(ctx context.Context, projectID int64, actor *auth.SessionUser) (Project, error)
	Delete(ctx context.Context, projectID int64, actor *auth.SessionUser) error
	UpsertMember(ctx context.Context, projectID, userID int64, projectRole string, actor *auth.SessionUser) error
	RemoveMember(ctx context.Context, projectID, userID int64, actor *auth.SessionUser) error
	ListTestCases(ctx context.Context, projectID int64, actor *auth.SessionUser) ([]ProjectTestCase, error)
	AddTestCases(ctx context.Context, projectID int64, testCaseIDs []int64, actor *auth.SessionUser) (int, error)
	RemoveTestCase(ctx context.Context, projectID, testCaseID int64, actor *auth.SessionUser) error
}

// Store implements Repository backed by PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a PostgreSQL-backed project store.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// IsValidStatus reports whether status is allowed by the database constraint.
func IsValidStatus(status string) bool {
	for _, s := range ValidStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// IsValidProjectRole reports whether role is allowed in project_members.
func IsValidProjectRole(role string) bool {
	for _, r := range ValidProjectRoles {
		if r == role {
			return true
		}
	}
	return false
}

// CanCreateProject reports whether a user's global role permits creating projects.
func CanCreateProject(user *auth.SessionUser) bool {
	if user == nil {
		return false
	}
	return user.Role == "admin" || user.Role == "qa_lead"
}

// CanManageProject reports whether a global or project-level role can edit/archive/manage members.
func CanManageProject(user *auth.SessionUser, projectRole string) bool {
	if user == nil {
		return false
	}
	if user.Role == "admin" {
		return true
	}
	return projectRole == "project_owner" || projectRole == "qa_lead"
}

// List returns projects visible to actor, filtered by search query, status, and sort order.
func (s *Store) List(ctx context.Context, actor *auth.SessionUser, query, status, sortBy string) ([]Project, error) {
	isAdmin := actor != nil && actor.Role == "admin"
	var actorID int64
	if actor != nil {
		actorID = actor.ID
	}

	orderClause := "p.updated_at DESC, p.id DESC"
	if sortBy == "name" {
		orderClause = "LOWER(p.name) ASC, p.id ASC"
	}

	sql := fmt.Sprintf(`
		SELECT p.id, p.code, p.name, p.description, p.owner_id,
		       u.full_name, u.initials, u.avatar_tone,
		       p.status, p.test_cases_visibility, p.initials, p.avatar_tone,
		       (SELECT COUNT(*) FROM testing_instances ti WHERE ti.project_id = p.id) AS instance_count,
		       (SELECT COUNT(*) FROM project_members pm2 WHERE pm2.project_id = p.id) AS member_count,
		       p.archived_at, p.created_at, p.updated_at
		FROM projects p
		JOIN users u ON u.id = p.owner_id
		WHERE ($1 = TRUE OR p.owner_id = $2 OR EXISTS (
		          SELECT 1 FROM project_members pm WHERE pm.project_id = p.id AND pm.user_id = $2
		      ))
		  AND ($3 = '' OR LOWER(p.name) LIKE '%%' || LOWER($3) || '%%'
		               OR LOWER(p.code) LIKE '%%' || LOWER($3) || '%%'
		               OR LOWER(u.full_name) LIKE '%%' || LOWER($3) || '%%')
		  AND ($4 = '' OR p.status = $4)
		ORDER BY %s
	`, orderClause)

	rows, err := s.pool.Query(ctx, sql, isAdmin, actorID, strings.TrimSpace(query), strings.TrimSpace(status))
	if err != nil {
		return nil, fmt.Errorf("listing projects: %w", err)
	}
	defer rows.Close()

	var result []Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(
			&p.ID, &p.Code, &p.Name, &p.Description, &p.OwnerID,
			&p.OwnerName, &p.OwnerInitials, &p.OwnerTone,
			&p.Status, &p.TestCasesVisibility, &p.Initials, &p.AvatarTone,
			&p.InstanceCount, &p.MemberCount,
			&p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scanning project row: %w", err)
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

// GetDetail fetches a project, its members, recent audit history, and the actor's effective project role.
func (s *Store) GetDetail(ctx context.Context, projectID int64, actor *auth.SessionUser) (Project, []Member, []AuditEntry, string, error) {
	const projSQL = `
		SELECT p.id, p.code, p.name, p.description, p.owner_id,
		       u.full_name, u.initials, u.avatar_tone,
		       p.status, p.test_cases_visibility, p.initials, p.avatar_tone,
		       (SELECT COUNT(*) FROM testing_instances ti WHERE ti.project_id = p.id) AS instance_count,
		       (SELECT COUNT(*) FROM project_members pm2 WHERE pm2.project_id = p.id) AS member_count,
		       p.archived_at, p.created_at, p.updated_at
		FROM projects p
		JOIN users u ON u.id = p.owner_id
		WHERE p.id = $1
	`
	var p Project
	err := s.pool.QueryRow(ctx, projSQL, projectID).Scan(
		&p.ID, &p.Code, &p.Name, &p.Description, &p.OwnerID,
		&p.OwnerName, &p.OwnerInitials, &p.OwnerTone,
		&p.Status, &p.TestCasesVisibility, &p.Initials, &p.AvatarTone,
		&p.InstanceCount, &p.MemberCount,
		&p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, nil, nil, "", ErrProjectNotFound
		}
		return Project{}, nil, nil, "", fmt.Errorf("fetching project %d: %w", projectID, err)
	}

	effectiveRole, err := s.resolveAccess(ctx, projectID, p.OwnerID, actor)
	if err != nil {
		return Project{}, nil, nil, "", err
	}

	const membersSQL = `
		SELECT pm.project_id, pm.user_id, u.full_name, u.email, u.initials, u.avatar_tone, u.role, pm.project_role, pm.added_at
		FROM project_members pm
		JOIN users u ON u.id = pm.user_id
		WHERE pm.project_id = $1
		ORDER BY (pm.project_role = 'project_owner') DESC, u.full_name ASC
	`
	mRows, err := s.pool.Query(ctx, membersSQL, projectID)
	if err != nil {
		return Project{}, nil, nil, "", fmt.Errorf("fetching project members: %w", err)
	}
	defer mRows.Close()

	var members []Member
	for mRows.Next() {
		var m Member
		if err := mRows.Scan(&m.ProjectID, &m.UserID, &m.FullName, &m.Email, &m.Initials, &m.AvatarTone, &m.GlobalRole, &m.ProjectRole, &m.AddedAt); err != nil {
			return Project{}, nil, nil, "", fmt.Errorf("scanning project member: %w", err)
		}
		members = append(members, m)
	}
	if err := mRows.Err(); err != nil {
		return Project{}, nil, nil, "", err
	}

	const auditSQL = `
		SELECT COALESCE(u.full_name, 'System'), a.action, a.summary, a.created_at
		FROM audit_logs a
		LEFT JOIN users u ON u.id = a.actor_id
		WHERE a.project_id = $1
		ORDER BY a.created_at DESC
		LIMIT 10
	`
	aRows, err := s.pool.Query(ctx, auditSQL, projectID)
	if err != nil {
		return Project{}, nil, nil, "", fmt.Errorf("fetching project audit logs: %w", err)
	}
	defer aRows.Close()

	var logs []AuditEntry
	for aRows.Next() {
		var entry AuditEntry
		if err := aRows.Scan(&entry.ActorName, &entry.Action, &entry.Summary, &entry.CreatedAt); err != nil {
			return Project{}, nil, nil, "", fmt.Errorf("scanning project audit log: %w", err)
		}
		logs = append(logs, entry)
	}
	if err := aRows.Err(); err != nil {
		return Project{}, nil, nil, "", err
	}

	return p, members, logs, effectiveRole, nil
}

// GetProjectDashboard returns live KPIs and testing instances for a project status page.
func (s *Store) GetProjectDashboard(ctx context.Context, projectID int64) (ProjectStats, []ProjectInstanceSummary, error) {
	var st ProjectStats
	const kpiSQL = `
		WITH latest_exec AS (
			SELECT DISTINCT ON (te.test_instance_case_id)
			       te.test_instance_case_id, te.status
			FROM test_executions te
			ORDER BY te.test_instance_case_id, te.executed_at DESC, te.id DESC
		),
		inst_cases AS (
			SELECT tic.id, COALESCE(le.status, 'Not run') AS status
			FROM test_instance_cases tic
			JOIN testing_instances ti ON ti.id = tic.testing_instance_id
			LEFT JOIN latest_exec le ON le.test_instance_case_id = tic.id
			WHERE ti.project_id = $1
		)
		SELECT
			(SELECT COUNT(*) FROM testing_instances WHERE project_id = $1),
			(SELECT COUNT(*) FROM testing_instances WHERE project_id = $1 AND status = 'In progress'),
			(SELECT COUNT(*) FROM inst_cases WHERE status <> 'Not applicable'),
			(SELECT COUNT(*) FROM inst_cases WHERE status = 'Passed'),
			(SELECT COUNT(*) FROM inst_cases WHERE status = 'Failed'),
			(SELECT COUNT(*) FROM defects WHERE project_id = $1 AND status <> 'Closed'),
			(SELECT COUNT(*) FROM defects WHERE project_id = $1 AND status <> 'Closed' AND severity = 'Critical'),
			(SELECT COUNT(*) FROM defects WHERE project_id = $1 AND status <> 'Closed' AND severity = 'High'),
			(SELECT COUNT(*) FROM requirements WHERE project_id = $1),
			(SELECT COUNT(DISTINCT r.id) FROM requirements r JOIN requirement_test_cases rtc ON rtc.requirement_id = r.id WHERE r.project_id = $1)
	`
	if err := s.pool.QueryRow(ctx, kpiSQL, projectID).Scan(
		&st.TotalInstances, &st.ActiveInstances,
		&st.ApplicableCases, &st.PassedCases, &st.FailedCases,
		&st.OpenDefects, &st.CriticalDefects, &st.HighDefects,
		&st.TotalReqs, &st.CoveredReqs,
	); err != nil {
		return ProjectStats{}, nil, err
	}
	if st.ApplicableCases > 0 {
		st.CompletionPct = (st.PassedCases * 100) / st.ApplicableCases
	}
	if st.TotalReqs > 0 {
		st.CoveragePct = (st.CoveredReqs * 100) / st.TotalReqs
	}

	const instSQL = `
		WITH latest_exec AS (
			SELECT DISTINCT ON (te.test_instance_case_id)
			       te.test_instance_case_id, te.status
			FROM test_executions te
			ORDER BY te.test_instance_case_id, te.executed_at DESC, te.id DESC
		)
		SELECT ti.id, ti.name, ti.build_version, ti.environment, ti.status,
		       COUNT(tic.id) FILTER (WHERE COALESCE(le.status, 'Not run') <> 'Not applicable') AS total_cases,
		       COUNT(tic.id) FILTER (WHERE le.status = 'Passed') AS passed,
		       COUNT(tic.id) FILTER (WHERE le.status = 'Failed') AS failed,
		       COUNT(tic.id) FILTER (WHERE le.status = 'Blocked') AS blocked
		FROM testing_instances ti
		LEFT JOIN test_instance_cases tic ON tic.testing_instance_id = ti.id
		LEFT JOIN latest_exec le ON le.test_instance_case_id = tic.id
		WHERE ti.project_id = $1
		GROUP BY ti.id
		ORDER BY ti.updated_at DESC, ti.id DESC
		LIMIT 15
	`
	rows, err := s.pool.Query(ctx, instSQL, projectID)
	if err != nil {
		return st, nil, err
	}
	defer rows.Close()

	var insts []ProjectInstanceSummary
	for rows.Next() {
		var item ProjectInstanceSummary
		if err := rows.Scan(&item.ID, &item.Name, &item.BuildVersion, &item.Environment, &item.Status,
			&item.TotalCases, &item.Passed, &item.Failed, &item.Blocked); err != nil {
			return st, nil, err
		}
		if item.TotalCases > 0 {
			item.CompletionPct = ((item.Passed + item.Failed + item.Blocked) * 100) / item.TotalCases
		}
		insts = append(insts, item)
	}
	return st, insts, rows.Err()
}

// Create inserts a new project, assigns the owner in project_members, and logs the action in one transaction.
func (s *Store) Create(ctx context.Context, input CreateInput, actor *auth.SessionUser) (Project, error) {
	if !CanCreateProject(actor) {
		return Project{}, ErrForbidden
	}

	status := strings.TrimSpace(input.Status)
	if status == "" {
		status = "Active"
	}
	if !IsValidStatus(status) {
		return Project{}, ErrInvalidStatus
	}

	ownerID := input.OwnerID
	if ownerID <= 0 {
		ownerID = actor.ID
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	code := strings.TrimSpace(strings.ToUpper(input.Code))
	if code == "" {
		var nextNum int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) + 1 FROM projects`).Scan(&nextNum); err != nil {
			return Project{}, fmt.Errorf("generating project code: %w", err)
		}
		code = fmt.Sprintf("PRJ-%03d", nextNum)
	}

	vis := strings.ToLower(strings.TrimSpace(input.TestCasesVisibility))
	if vis != "public" {
		vis = "private"
	}

	initials := users.ComputeInitials(input.Name)

	const insertSQL = `
		INSERT INTO projects (code, name, description, owner_id, status, test_cases_visibility, initials, avatar_tone)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'indigo')
		RETURNING id, code, name, description, owner_id, status, test_cases_visibility, initials, avatar_tone, archived_at, created_at, updated_at
	`
	var p Project
	err = tx.QueryRow(ctx, insertSQL,
		code,
		strings.TrimSpace(input.Name),
		strings.TrimSpace(input.Description),
		ownerID,
		status,
		vis,
		initials,
	).Scan(&p.ID, &p.Code, &p.Name, &p.Description, &p.OwnerID, &p.Status, &p.TestCasesVisibility, &p.Initials, &p.AvatarTone, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Project{}, ErrDuplicateCode
		}
		return Project{}, fmt.Errorf("inserting project: %w", err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO project_members (project_id, user_id, project_role) VALUES ($1, $2, 'project_owner')
		 ON CONFLICT (project_id, user_id) DO UPDATE SET project_role = 'project_owner'`,
		p.ID, ownerID,
	); err != nil {
		return Project{}, fmt.Errorf("adding project owner to members: %w", err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project', $2, 'created', $3)`,
		actor.ID, p.ID, fmt.Sprintf("Created project %s (%s)", p.Name, p.Code),
	); err != nil {
		return Project{}, fmt.Errorf("recording project audit log: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Project{}, fmt.Errorf("committing project creation: %w", err)
	}
	return p, nil
}

// Update edits project details and ensures the owner remains a project member.
func (s *Store) Update(ctx context.Context, projectID int64, input UpdateInput, actor *auth.SessionUser) (Project, error) {
	if !IsValidStatus(input.Status) {
		return Project{}, ErrInvalidStatus
	}

	role, err := s.checkManagePermission(ctx, projectID, actor)
	if err != nil {
		return Project{}, err
	}
	_ = role

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	vis := strings.ToLower(strings.TrimSpace(input.TestCasesVisibility))
	if vis != "public" {
		vis = "private"
	}

	initials := users.ComputeInitials(input.Name)
	const updateSQL = `
		UPDATE projects
		SET name = $1,
		    description = $2,
		    owner_id = $3,
		    status = $4::varchar(20),
		    test_cases_visibility = $5,
		    initials = $6,
		    archived_at = CASE WHEN $4::text = 'Archived' THEN COALESCE(archived_at, NOW()) ELSE NULL END,
		    updated_at = NOW()
		WHERE id = $7
		RETURNING id, code, name, description, owner_id, status, test_cases_visibility, initials, avatar_tone, archived_at, created_at, updated_at
	`
	var p Project
	err = tx.QueryRow(ctx, updateSQL,
		strings.TrimSpace(input.Name),
		strings.TrimSpace(input.Description),
		input.OwnerID,
		input.Status,
		vis,
		initials,
		projectID,
	).Scan(&p.ID, &p.Code, &p.Name, &p.Description, &p.OwnerID, &p.Status, &p.TestCasesVisibility, &p.Initials, &p.AvatarTone, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, ErrProjectNotFound
		}
		return Project{}, fmt.Errorf("updating project %d: %w", projectID, err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO project_members (project_id, user_id, project_role) VALUES ($1, $2, 'project_owner')
		 ON CONFLICT (project_id, user_id) DO UPDATE SET project_role = 'project_owner'`,
		projectID, input.OwnerID,
	); err != nil {
		return Project{}, fmt.Errorf("updating project owner membership: %w", err)
	}

	if vis == "public" {
		if _, err := tx.Exec(ctx, `UPDATE test_cases SET project_id = NULL, updated_at = NOW() WHERE project_id = $1`, projectID); err != nil {
			return Project{}, fmt.Errorf("publishing project test cases: %w", err)
		}
	} else {
		if _, err := tx.Exec(ctx, `UPDATE test_cases SET project_id = $1, updated_at = NOW() WHERE origin_project_id = $1`, projectID); err != nil {
			return Project{}, fmt.Errorf("privatizing project test cases: %w", err)
		}
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project', $2, 'updated', $3)`,
		actor.ID, projectID, fmt.Sprintf("Updated project %s (%s)", p.Name, p.Status),
	); err != nil {
		return Project{}, fmt.Errorf("recording project update audit log: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Project{}, fmt.Errorf("committing project update: %w", err)
	}
	return p, nil
}

// Archive marks a project as Archived in a transaction with an audit entry.
func (s *Store) Archive(ctx context.Context, projectID int64, actor *auth.SessionUser) (Project, error) {
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return Project{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const sql = `
		UPDATE projects
		SET status = 'Archived', archived_at = COALESCE(archived_at, NOW()), updated_at = NOW()
		WHERE id = $1
		RETURNING id, code, name, description, owner_id, status, initials, avatar_tone, archived_at, created_at, updated_at
	`
	var p Project
	err = tx.QueryRow(ctx, sql, projectID).
		Scan(&p.ID, &p.Code, &p.Name, &p.Description, &p.OwnerID, &p.Status, &p.Initials, &p.AvatarTone, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, ErrProjectNotFound
		}
		return Project{}, fmt.Errorf("archiving project %d: %w", projectID, err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project', $2, 'archived', $3)`,
		actor.ID, projectID, fmt.Sprintf("Archived project %s", p.Name),
	); err != nil {
		return Project{}, fmt.Errorf("recording project archive audit log: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Project{}, fmt.Errorf("committing project archive: %w", err)
	}
	return p, nil
}

// Restore reactivates an archived project by setting status to Active and clearing archived_at.
func (s *Store) Restore(ctx context.Context, projectID int64, actor *auth.SessionUser) (Project, error) {
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return Project{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Project{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const sql = `
		UPDATE projects
		SET status = 'Active', archived_at = NULL, updated_at = NOW()
		WHERE id = $1
		RETURNING id, code, name, description, owner_id, status, initials, avatar_tone, archived_at, created_at, updated_at
	`
	var p Project
	err = tx.QueryRow(ctx, sql, projectID).
		Scan(&p.ID, &p.Code, &p.Name, &p.Description, &p.OwnerID, &p.Status, &p.Initials, &p.AvatarTone, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Project{}, ErrProjectNotFound
		}
		return Project{}, fmt.Errorf("restoring project %d: %w", projectID, err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project', $2, 'restored', $3)`,
		actor.ID, projectID, fmt.Sprintf("Restored project %s to Active", p.Name),
	); err != nil {
		return Project{}, fmt.Errorf("recording project restore audit log: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Project{}, fmt.Errorf("committing project restore: %w", err)
	}
	return p, nil
}

// Delete permanently removes a project and its dependent data, recording the action in the audit log.
func (s *Store) Delete(ctx context.Context, projectID int64, actor *auth.SessionUser) error {
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var projectName string
	if err := tx.QueryRow(ctx, `SELECT name FROM projects WHERE id = $1 FOR UPDATE`, projectID).Scan(&projectName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProjectNotFound
		}
		return fmt.Errorf("loading project %d for deletion: %w", projectID, err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project', $2, 'deleted', $3)`,
		actor.ID, projectID, fmt.Sprintf("Permanently deleted project %s", projectName),
	); err != nil {
		return fmt.Errorf("recording project deletion audit log: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM projects WHERE id = $1`, projectID); err != nil {
		return fmt.Errorf("deleting project %d: %w", projectID, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing project deletion: %w", err)
	}
	return nil
}

// UpsertMember adds a user to a project or updates their project-level role.
func (s *Store) UpsertMember(ctx context.Context, projectID, userID int64, projectRole string, actor *auth.SessionUser) error {
	if !IsValidProjectRole(projectRole) {
		return ErrInvalidRole
	}
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO project_members (project_id, user_id, project_role)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (project_id, user_id) DO UPDATE SET project_role = EXCLUDED.project_role`,
		projectID, userID, projectRole,
	); err != nil {
		return fmt.Errorf("assigning project member: %w", err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project_member', $3, 'assigned', $4)`,
		actor.ID, projectID, userID, fmt.Sprintf("Assigned user #%d as %s", userID, projectRole),
	); err != nil {
		return fmt.Errorf("recording member audit log: %w", err)
	}

	return tx.Commit(ctx)
}

// ListTestCases returns reusable test cases assigned to this project.
func (s *Store) ListTestCases(ctx context.Context, projectID int64, actor *auth.SessionUser) ([]ProjectTestCase, error) {
	var ownerID int64
	if err := s.pool.QueryRow(ctx, `SELECT owner_id FROM projects WHERE id = $1`, projectID).Scan(&ownerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrProjectNotFound
		}
		return nil, err
	}
	if _, err := s.resolveAccess(ctx, projectID, ownerID, actor); err != nil {
		return nil, err
	}

	const sql = `
		SELECT tc.id, tc.code, v.title, cat.name, tc.priority, tc.current_version_number, ptc.added_at
		FROM project_test_cases ptc
		JOIN test_cases tc ON tc.id = ptc.test_case_id
		JOIN test_categories cat ON cat.id = tc.category_id
		JOIN test_case_versions v ON v.test_case_id = tc.id AND v.version_number = tc.current_version_number
		WHERE ptc.project_id = $1 AND tc.status <> 'Archived'
		ORDER BY tc.code ASC
	`
	rows, err := s.pool.Query(ctx, sql, projectID)
	if err != nil {
		return nil, fmt.Errorf("listing project test cases: %w", err)
	}
	defer rows.Close()

	var out []ProjectTestCase
	for rows.Next() {
		var ptc ProjectTestCase
		if err := rows.Scan(&ptc.TestCaseID, &ptc.Code, &ptc.Title, &ptc.CategoryName, &ptc.Priority, &ptc.VersionNumber, &ptc.AddedAt); err != nil {
			return nil, err
		}
		out = append(out, ptc)
	}
	return out, rows.Err()
}

// AddTestCases assigns reusable library test cases to a project's suite.
func (s *Store) AddTestCases(ctx context.Context, projectID int64, testCaseIDs []int64, actor *auth.SessionUser) (int, error) {
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return 0, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	added := 0
	for _, tcID := range testCaseIDs {
		if tcID <= 0 {
			continue
		}
		tag, err := tx.Exec(ctx,
			`INSERT INTO project_test_cases (project_id, test_case_id, added_by)
			 SELECT $1, id, $3 FROM test_cases
			 WHERE id = $2 AND status <> 'Archived' AND (project_id IS NULL OR project_id = $1)
			 ON CONFLICT (project_id, test_case_id) DO NOTHING`,
			projectID, tcID, actor.ID,
		)
		if err != nil {
			return 0, err
		}
		added += int(tag.RowsAffected())
	}

	// Automatically link newly assigned project test cases to matching requirements (by Module or REQ-XXX code).
	if _, err := tx.Exec(ctx, `
		INSERT INTO requirement_test_cases (requirement_id, test_case_id)
		SELECT r.id, tc.id
		FROM requirements r
		JOIN project_test_cases ptc ON ptc.project_id = r.project_id
		JOIN test_cases tc ON tc.id = ptc.test_case_id
		JOIN test_case_versions v ON v.test_case_id = tc.id AND v.version_number = tc.current_version_number
		WHERE r.project_id = $1
		  AND (
		      (NULLIF(TRIM(tc.module), '') IS NOT NULL AND (r.title ILIKE '%' || TRIM(tc.module) || '%' OR r.description ILIKE '%' || TRIM(tc.module) || '%'))
		      OR v.title ILIKE '%' || r.code || '%'
		      OR v.description ILIKE '%' || r.code || '%'
		      OR v.test_inputs ILIKE '%' || r.code || '%'
		  )
		ON CONFLICT (requirement_id, test_case_id) DO NOTHING
	`, projectID); err != nil {
		return 0, fmt.Errorf("auto-linking project traceability: %w", err)
	}

	if added > 0 {
		if _, err := tx.Exec(ctx,
			`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
			 VALUES ($1, $2, 'project', $2, 'assigned_test_cases', $3)`,
			actor.ID, projectID, fmt.Sprintf("Added %d test case(s) to project suite", added),
		); err != nil {
			return 0, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return added, nil
}

// RemoveTestCase removes a test case from the project's suite (existing instances keep their pinned copy).
func (s *Store) RemoveTestCase(ctx context.Context, projectID, testCaseID int64, actor *auth.SessionUser) error {
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`DELETE FROM project_test_cases WHERE project_id = $1 AND test_case_id = $2`,
		projectID, testCaseID,
	); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project', $2, 'removed_test_case', $3)`,
		actor.ID, projectID, fmt.Sprintf("Removed test case #%d from project suite", testCaseID),
	); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// RemoveMember removes a user from a project unless they are the current project owner.
func (s *Store) RemoveMember(ctx context.Context, projectID, userID int64, actor *auth.SessionUser) error {
	if _, err := s.checkManagePermission(ctx, projectID, actor); err != nil {
		return err
	}

	var ownerID int64
	err := s.pool.QueryRow(ctx, `SELECT owner_id FROM projects WHERE id = $1`, projectID).Scan(&ownerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProjectNotFound
		}
		return fmt.Errorf("checking project owner: %w", err)
	}
	if ownerID == userID {
		return ErrOwnerRemoval
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `DELETE FROM project_members WHERE project_id = $1 AND user_id = $2`, projectID, userID); err != nil {
		return fmt.Errorf("removing project member: %w", err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, project_id, entity_type, entity_id, action, summary)
		 VALUES ($1, $2, 'project_member', $3, 'removed', $4)`,
		actor.ID, projectID, userID, fmt.Sprintf("Removed user #%d from project", userID),
	); err != nil {
		return fmt.Errorf("recording member removal audit log: %w", err)
	}

	return tx.Commit(ctx)
}

func (s *Store) resolveAccess(ctx context.Context, projectID, ownerID int64, actor *auth.SessionUser) (string, error) {
	if actor == nil {
		return "", ErrForbidden
	}
	if actor.Role == "admin" {
		return "admin", nil
	}
	if ownerID == actor.ID {
		return "project_owner", nil
	}

	var role string
	err := s.pool.QueryRow(ctx,
		`SELECT project_role FROM project_members WHERE project_id = $1 AND user_id = $2`,
		projectID, actor.ID,
	).Scan(&role)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrForbidden
		}
		return "", fmt.Errorf("checking project membership: %w", err)
	}
	return role, nil
}

func (s *Store) checkManagePermission(ctx context.Context, projectID int64, actor *auth.SessionUser) (string, error) {
	var ownerID int64
	err := s.pool.QueryRow(ctx, `SELECT owner_id FROM projects WHERE id = $1`, projectID).Scan(&ownerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrProjectNotFound
		}
		return "", fmt.Errorf("checking project %d: %w", projectID, err)
	}

	role, err := s.resolveAccess(ctx, projectID, ownerID, actor)
	if err != nil {
		return "", err
	}
	if !CanManageProject(actor, role) {
		return "", ErrForbidden
	}
	return role, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
