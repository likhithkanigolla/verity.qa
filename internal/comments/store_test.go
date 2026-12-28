package comments

import (
	"strings"
	"testing"

	"verity-qa/internal/auth"
)

func TestCanCommentExcludesViewers(t *testing.T) {
	if CanComment(nil, "qa_engineer") {
		t.Fatal("nil actor must not comment")
	}
	if CanComment(&auth.SessionUser{Role: "viewer"}, "project_owner") {
		t.Fatal("global viewer must not comment")
	}
	if CanComment(&auth.SessionUser{Role: "developer"}, "viewer") {
		t.Fatal("project viewer must not comment")
	}
	if !CanComment(&auth.SessionUser{Role: "developer"}, "developer") {
		t.Fatal("non-viewer project role should be able to comment")
	}
}

func TestNormalizeComment(t *testing.T) {
	if _, err := normalizeComment(" \n\t "); err != ErrInvalidComment {
		t.Fatalf("expected empty comment to fail, got %v", err)
	}
	if _, err := normalizeComment(strings.Repeat("a", MaxCommentLength+1)); err != ErrInvalidComment {
		t.Fatalf("expected overlong comment to fail, got %v", err)
	}
	got, err := normalizeComment("  looks good \n")
	if err != nil || got != "looks good" {
		t.Fatalf("expected whitespace to be trimmed, got %q, %v", got, err)
	}
}

func TestParseMentionIDs(t *testing.T) {
	ids, err := ParseMentionIDs("12, 34")
	if err != nil || len(ids) != 2 || ids[0] != 12 || ids[1] != 34 {
		t.Fatalf("expected two parsed mention IDs, got %v, %v", ids, err)
	}
	ids, err = ParseMentionIDs("12,all")
	if err != nil || len(ids) != 2 || ids[0] != 12 || ids[1] != MentionAllID {
		t.Fatalf("expected @all and user IDs to parse, got %v, %v", ids, err)
	}
	for _, raw := range []string{"12,12", "all,all", "0", "not-an-id", "1,2,3,4,5,6,7,8,9,10,11"} {
		if _, err := ParseMentionIDs(raw); err != ErrInvalidMentions {
			t.Errorf("expected %q to be rejected, got %v", raw, err)
		}
	}
}
