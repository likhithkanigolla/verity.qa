CREATE TABLE discussion_comment_mentions (
    id BIGSERIAL PRIMARY KEY,
    comment_id BIGINT NOT NULL REFERENCES discussion_comments(id) ON DELETE CASCADE,
    mentioned_user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    read_at TIMESTAMPTZ,
    UNIQUE (comment_id, mentioned_user_id)
);

CREATE INDEX idx_discussion_comment_mentions_user
    ON discussion_comment_mentions(mentioned_user_id, created_at DESC, id DESC);
