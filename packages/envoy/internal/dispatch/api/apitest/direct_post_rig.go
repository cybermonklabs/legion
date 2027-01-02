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

// SeedPostLink stores a mention of (toKind, toID) by a post. No block of the post holds the link.
func SeedPostLink(t *testing.T, database *store.Store, post, toKind, toID string) {
	t.Helper()
	SeedExec(t, database, "a mention of "+toKind+" "+toID+" by the post "+post, `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ('comment', $1::uuid, '', 'mentions', $2, $3, now())`, post, toKind, toID)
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
