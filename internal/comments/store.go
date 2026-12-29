package comments

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"verity-qa/internal/auth"
)

const MaxCommentLength = 5000

var (
	ErrForbidden            = errors.New("not allowed to view or comment on this item")
	ErrTargetNotFound       = errors.New("discussion target not found")
	ErrInvalidComment       = errors.New("comment must contain 1 to 5000 characters")
	ErrInvalidMentions      = errors.New("one or more mentioned users are not available in this project")
	ErrNotificationNotFound = errors.New("notification not found")
)

const MaxCommentMentions = 10
const MentionAllID int64 = -1

type Comment struct {
	ID             int64
	AuthorName     string
	AuthorInitials string
	AuthorTone     string
	Body           string
	CreatedAt      time.Time
}

type MentionUser struct {
	ID       int64
	FullName string
}

type MentionNotification struct {
	ID        int64
	ActorName string
	Body      string
	CreatedAt time.Time
	Read      bool
	Href      string
}

func ParseMentionIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > MaxCommentMentions+1 {
		return nil, ErrInvalidMentions
	}
	ids := make([]int64, 0, len(parts))
	seen := make(map[int64]struct{}, len(parts))
	explicitCount := 0
	for _, part := range parts {
		if strings.EqualFold(strings.TrimSpace(part), "all") {
			if _, exists := seen[MentionAllID]; exists {
				return nil, ErrInvalidMentions
			}
			seen[MentionAllID] = struct{}{}
			ids = append(ids, MentionAllID)
			continue
		}
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id <= 0 {
			return nil, ErrInvalidMentions
		}
		if _, exists := seen[id]; exists {
			return nil, ErrInvalidMentions
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		explicitCount++
		if explicitCount > MaxCommentMentions {
			return nil, ErrInvalidMentions
		}
	}
	return ids, nil
}

type Repository interface {
	ListExecutionCase(ctx context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) ([]Comment, error)
	MentionUsersForExecutionCase(ctx context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) ([]MentionUser, error)
	AddExecutionCase(ctx context.Context, instanceID, caseItemID int64, body string, mentionIDs []int64, actor *auth.SessionUser) error
	ListDefect(ctx context.Context, defectID int64, actor *auth.SessionUser) ([]Comment, error)
	MentionUsersForDefect(ctx context.Context, defectID int64, actor *auth.SessionUser) ([]MentionUser, error)
	AddDefect(ctx context.Context, defectID int64, body string, mentionIDs []int64, actor *auth.SessionUser) error
	ListMentionNotifications(ctx context.Context, userID int64) ([]MentionNotification, error)
	ReadMentionNotification(ctx context.Context, notificationID, userID int64) (string, error)
}

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

func CanComment(actor *auth.SessionUser, projectRole string) bool {
	return actor != nil && actor.Role != "viewer" && projectRole != "viewer"
}

func (s *Store) ListExecutionCase(ctx context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) ([]Comment, error) {
	if _, _, err := s.executionCaseAccess(ctx, instanceID, caseItemID, actor); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, u.full_name, COALESCE(u.initials, ''), COALESCE(u.avatar_tone, 'indigo'), c.body, c.created_at
		FROM discussion_comments c
		JOIN users u ON u.id = c.author_id
		WHERE c.execution_case_id = $1
		ORDER BY c.created_at DESC, c.id DESC
		LIMIT 200
	`, caseItemID)
	if err != nil {
		return nil, fmt.Errorf("listing execution discussion: %w", err)
	}
	defer rows.Close()

	var list []Comment
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.AuthorName, &c.AuthorInitials, &c.AuthorTone, &c.Body, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning execution discussion: %w", err)
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading execution discussion: %w", err)
	}
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	return list, nil
}

func (s *Store) MentionUsersForExecutionCase(ctx context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) ([]MentionUser, error) {
	projectID, _, err := s.executionCaseAccess(ctx, instanceID, caseItemID, actor)
	if err != nil {
		return nil, err
	}
	return s.mentionUsersForProject(ctx, projectID, actor.ID)
}

func (s *Store) AddExecutionCase(ctx context.Context, instanceID, caseItemID int64, body string, mentionIDs []int64, actor *auth.SessionUser) error {
	body, err := normalizeComment(body)
	if err != nil {
		return err
	}
	projectID, role, err := s.executionCaseAccess(ctx, instanceID, caseItemID, actor)
	if err != nil {
		return err
	}
	if !CanComment(actor, role) {
		return ErrForbidden
	}
	mentionIDs, err = s.resolveMentionIDs(ctx, projectID, actor.ID, body, mentionIDs)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting execution comment transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	var commentID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO discussion_comments (execution_case_id, author_id, body)
		VALUES ($1, $2, $3)
		RETURNING id
	`, caseItemID, actor.ID, body).Scan(&commentID)
	if err != nil {
		return fmt.Errorf("adding execution discussion comment: %w", err)
	}
	if err := insertMentions(ctx, tx, commentID, mentionIDs); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing execution discussion comment: %w", err)
	}
	return nil
}

func (s *Store) ListDefect(ctx context.Context, defectID int64, actor *auth.SessionUser) ([]Comment, error) {
	if _, _, err := s.defectAccess(ctx, defectID, actor); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, u.full_name, COALESCE(u.initials, ''), COALESCE(u.avatar_tone, 'indigo'), c.body, c.created_at
		FROM discussion_comments c
		JOIN users u ON u.id = c.author_id
		WHERE c.defect_id = $1
		ORDER BY c.created_at DESC, c.id DESC
		LIMIT 200
	`, defectID)
	if err != nil {
		return nil, fmt.Errorf("listing defect discussion: %w", err)
	}
	defer rows.Close()

	var list []Comment
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.AuthorName, &c.AuthorInitials, &c.AuthorTone, &c.Body, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning defect discussion: %w", err)
		}
		list = append(list, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading defect discussion: %w", err)
	}
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	return list, nil
}

func (s *Store) MentionUsersForDefect(ctx context.Context, defectID int64, actor *auth.SessionUser) ([]MentionUser, error) {
	projectID, _, err := s.defectAccess(ctx, defectID, actor)
	if err != nil {
		return nil, err
	}
	return s.mentionUsersForProject(ctx, projectID, actor.ID)
}

func (s *Store) AddDefect(ctx context.Context, defectID int64, body string, mentionIDs []int64, actor *auth.SessionUser) error {
	body, err := normalizeComment(body)
	if err != nil {
		return err
	}
	projectID, role, err := s.defectAccess(ctx, defectID, actor)
	if err != nil {
		return err
	}
	if !CanComment(actor, role) {
		return ErrForbidden
	}
	mentionIDs, err = s.resolveMentionIDs(ctx, projectID, actor.ID, body, mentionIDs)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting defect comment transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	var commentID int64
	err = tx.QueryRow(ctx, `
		INSERT INTO discussion_comments (defect_id, author_id, body)
		VALUES ($1, $2, $3)
		RETURNING id
	`, defectID, actor.ID, body).Scan(&commentID)
	if err != nil {
		return fmt.Errorf("adding defect discussion comment: %w", err)
	}
	if err := insertMentions(ctx, tx, commentID, mentionIDs); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing defect discussion comment: %w", err)
	}
	return nil
}

func (s *Store) executionCaseAccess(ctx context.Context, instanceID, caseItemID int64, actor *auth.SessionUser) (int64, string, error) {
	if actor == nil {
		return 0, "", ErrForbidden
	}
	var projectID int64
	var ownerID int64
	var projectRole string
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, p.owner_id, COALESCE(pm.project_role, '')
		FROM test_instance_cases tic
		JOIN testing_instances ti ON ti.id = tic.testing_instance_id
		JOIN projects p ON p.id = ti.project_id
		LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.user_id = $3
		WHERE tic.testing_instance_id = $1 AND tic.id = $2
	`, instanceID, caseItemID, actor.ID).Scan(&projectID, &ownerID, &projectRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrTargetNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("checking execution discussion access: %w", err)
	}
	if actor.Role == "admin" {
		return projectID, "admin", nil
	}
	if ownerID == actor.ID {
		return projectID, "project_owner", nil
	}
	if projectRole == "" {
		return 0, "", ErrForbidden
	}
	return projectID, projectRole, nil
}

func (s *Store) defectAccess(ctx context.Context, defectID int64, actor *auth.SessionUser) (int64, string, error) {
	if actor == nil {
		return 0, "", ErrForbidden
	}
	var projectID int64
	var ownerID int64
	var projectRole string
	err := s.pool.QueryRow(ctx, `
		SELECT p.id, p.owner_id, COALESCE(pm.project_role, '')
		FROM defects d
		JOIN projects p ON p.id = d.project_id
		LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.user_id = $2
		WHERE d.id = $1
	`, defectID, actor.ID).Scan(&projectID, &ownerID, &projectRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrTargetNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("checking defect discussion access: %w", err)
	}
	if actor.Role == "admin" {
		return projectID, "admin", nil
	}
	if ownerID == actor.ID {
		return projectID, "project_owner", nil
	}
	if projectRole == "" {
		return 0, "", ErrForbidden
	}
	return projectID, projectRole, nil
}

func (s *Store) mentionUsersForProject(ctx context.Context, projectID, actorID int64) ([]MentionUser, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.full_name
		FROM users u
		WHERE u.is_active AND u.id <> $2
		  AND (
			EXISTS (SELECT 1 FROM projects p WHERE p.id = $1 AND p.owner_id = u.id)
			OR EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id = $1 AND pm.user_id = u.id)
		  )
		ORDER BY u.full_name, u.id
	`, projectID, actorID)
	if err != nil {
		return nil, fmt.Errorf("listing discussion mention users: %w", err)
	}
	defer rows.Close()

	var list []MentionUser
	for rows.Next() {
		var user MentionUser
		if err := rows.Scan(&user.ID, &user.FullName); err != nil {
			return nil, fmt.Errorf("scanning discussion mention user: %w", err)
		}
		list = append(list, user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading discussion mention users: %w", err)
	}
	return list, nil
}

func (s *Store) validateMentionIDs(ctx context.Context, projectID, actorID int64, body string, mentionIDs []int64) error {
	if len(mentionIDs) > MaxCommentMentions {
		return ErrInvalidMentions
	}
	seen := make(map[int64]struct{}, len(mentionIDs))
	for _, id := range mentionIDs {
		if id <= 0 {
			return ErrInvalidMentions
		}
		if _, exists := seen[id]; exists {
			return ErrInvalidMentions
		}
		seen[id] = struct{}{}
	}
	if len(mentionIDs) == 0 {
		return nil
	}

	rows, err := s.pool.Query(ctx, `
		SELECT u.id, u.full_name
		FROM users u
		WHERE u.id = ANY($1::bigint[]) AND u.is_active AND u.id <> $2
		  AND (
			EXISTS (SELECT 1 FROM projects p WHERE p.id = $3 AND p.owner_id = u.id)
			OR EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id = $3 AND pm.user_id = u.id)
		  )
	`, mentionIDs, actorID, projectID)
	if err != nil {
		return fmt.Errorf("validating discussion mentions: %w", err)
	}
	defer rows.Close()

	found := make(map[int64]struct{}, len(mentionIDs))
	for rows.Next() {
		var id int64
		var fullName string
		if err := rows.Scan(&id, &fullName); err != nil {
			return fmt.Errorf("scanning discussion mention: %w", err)
		}
		if !strings.Contains(body, "@"+fullName) {
			return ErrInvalidMentions
		}
		found[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading discussion mentions: %w", err)
	}
	if len(found) != len(mentionIDs) {
		return ErrInvalidMentions
	}
	return nil
}

func (s *Store) resolveMentionIDs(ctx context.Context, projectID, actorID int64, body string, mentionIDs []int64) ([]int64, error) {
	for _, id := range mentionIDs {
		if id != MentionAllID {
			continue
		}
		if !strings.Contains(strings.ToLower(body), "@all") {
			return nil, ErrInvalidMentions
		}
		users, err := s.mentionUsersForProject(ctx, projectID, actorID)
		if err != nil {
			return nil, err
		}
		allIDs := make([]int64, 0, len(users))
		for _, user := range users {
			allIDs = append(allIDs, user.ID)
		}
		return allIDs, nil
	}
	if err := s.validateMentionIDs(ctx, projectID, actorID, body, mentionIDs); err != nil {
		return nil, err
	}
	return mentionIDs, nil
}

func insertMentions(ctx context.Context, tx pgx.Tx, commentID int64, mentionIDs []int64) error {
	for _, userID := range mentionIDs {
		if _, err := tx.Exec(ctx, `
			INSERT INTO discussion_comment_mentions (comment_id, mentioned_user_id)
			VALUES ($1, $2)
		`, commentID, userID); err != nil {
			return fmt.Errorf("saving discussion mention: %w", err)
		}
	}
	return nil
}

func (s *Store) ListMentionNotifications(ctx context.Context, userID int64) ([]MentionNotification, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, actor.full_name, c.body, m.created_at, m.read_at IS NOT NULL,
		       CASE
		         WHEN c.execution_case_id IS NOT NULL
		           THEN '/executions/' || tic.testing_instance_id::text || '/cases/' || tic.id::text
		         ELSE '/defects/' || d.id::text
		       END
		FROM discussion_comment_mentions m
		JOIN discussion_comments c ON c.id = m.comment_id
		JOIN users actor ON actor.id = c.author_id
		LEFT JOIN test_instance_cases tic ON tic.id = c.execution_case_id
		LEFT JOIN defects d ON d.id = c.defect_id
		WHERE m.mentioned_user_id = $1
		ORDER BY (m.read_at IS NOT NULL), m.created_at DESC, m.id DESC
		LIMIT 20
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("listing mention notifications: %w", err)
	}
	defer rows.Close()

	var list []MentionNotification
	for rows.Next() {
		var notification MentionNotification
		if err := rows.Scan(&notification.ID, &notification.ActorName, &notification.Body, &notification.CreatedAt, &notification.Read, &notification.Href); err != nil {
			return nil, fmt.Errorf("scanning mention notification: %w", err)
		}
		notification.Body = notificationSummary(notification.Body)
		list = append(list, notification)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading mention notifications: %w", err)
	}
	return list, nil
}

func (s *Store) ReadMentionNotification(ctx context.Context, notificationID, userID int64) (string, error) {
	var href string
	err := s.pool.QueryRow(ctx, `
		WITH updated AS (
			UPDATE discussion_comment_mentions
			SET read_at = COALESCE(read_at, NOW())
			WHERE id = $1 AND mentioned_user_id = $2
			RETURNING comment_id
		)
		SELECT CASE
		         WHEN c.execution_case_id IS NOT NULL
		           THEN '/executions/' || tic.testing_instance_id::text || '/cases/' || tic.id::text
		         ELSE '/defects/' || d.id::text
		       END
		FROM updated m
		JOIN discussion_comments c ON c.id = m.comment_id
		LEFT JOIN test_instance_cases tic ON tic.id = c.execution_case_id
		LEFT JOIN defects d ON d.id = c.defect_id
	`, notificationID, userID).Scan(&href)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotificationNotFound
	}
	if err != nil {
		return "", fmt.Errorf("marking mention notification as read: %w", err)
	}
	return href, nil
}

func notificationSummary(body string) string {
	const maxRunes = 140
	runes := []rune(body)
	if len(runes) <= maxRunes {
		return body
	}
	return string(runes[:maxRunes]) + "..."
}

func normalizeComment(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > MaxCommentLength {
		return "", ErrInvalidComment
	}
	return body, nil
}
