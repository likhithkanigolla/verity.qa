CREATE TABLE discussion_comments (
    id BIGSERIAL PRIMARY KEY,
    execution_case_id BIGINT REFERENCES test_instance_cases(id) ON DELETE CASCADE,
    defect_id BIGINT REFERENCES defects(id) ON DELETE CASCADE,
    author_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    body TEXT NOT NULL CHECK (length(btrim(body)) > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (
        (execution_case_id IS NOT NULL AND defect_id IS NULL) OR
        (execution_case_id IS NULL AND defect_id IS NOT NULL)
    )
);

CREATE INDEX idx_discussion_comments_execution_case
    ON discussion_comments(execution_case_id, created_at, id)
    WHERE execution_case_id IS NOT NULL;

CREATE INDEX idx_discussion_comments_defect
    ON discussion_comments(defect_id, created_at, id)
    WHERE defect_id IS NOT NULL;
