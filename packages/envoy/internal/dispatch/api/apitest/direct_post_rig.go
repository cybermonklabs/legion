//go:build testhooks

package apitest

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	DirectSession    = "s-alpha"
	StrangerSession  = "s-beta"
	SuccessorSession = "s-gamma"
	DirectRole       = "r-alpha"
)

func DirectText(what string) string {
	return what + " " + uuid.NewString()
}

// SeedDirectPost writes a post of alice's to DirectSession, a comment of no issue and no document,
// and returns its id.
func SeedDirectPost(t *testing.T, database *store.Store) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (author, body, direct_session_id) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		DirectText("A direct post"), DirectSession).Scan(&id); err != nil {
		t.Fatalf("write a direct post to %s: %v", DirectSession, err)
	}
	return id
}

// SeedPostLink stores a mention of (toKind, toID) under each kind that a stored link gives a post as
// its source, comment and message. No block of the post holds the link.
func SeedPostLink(t *testing.T, database *store.Store, post, toKind, toID string) {
	t.Helper()
	for _, from := range []string{"comment", "message"} {
		SeedExec(t, database, "a mention of "+toKind+" "+toID+" by the "+from+" "+post,
			`insert into refs (from_kind, from_id, kind, to_kind, to_id) values ($1, $2, 'mentions', $3, $4)`, from, post, toKind, toID)
	}
}

func RequireDirectRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, text string) {
	t.Helper()
	if response.Code != status || RefusalCode(response.Body.Bytes()) != code {
		t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if text != "" && strings.Contains(response.Body.String(), text) {
		t.Errorf("%s: the refusal holds the post's text %q: %s", what, text, response.Body.String())
	}
}
