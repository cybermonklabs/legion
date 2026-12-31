//go:build testhooks

package apitest

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NextLinkOf(t testing.TB, resp *httptest.ResponseRecorder) (string, continuation.Token) {
	t.Helper()
	var next []string
	for _, value := range resp.Header().Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			next = append(next, value)
		}
	}
	if len(next) != 1 {
		t.Fatalf(`the answer carries %d Link values with rel="next", want one: %q`, len(next), resp.Header().Values("Link"))
	}
	target, ok := strings.CutSuffix(strings.TrimPrefix(next[0], "<"), `>; rel="next"`)
	if !ok {
		t.Fatalf(`Link %q is not <target>; rel="next"`, next[0])
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("Link target %q: %v", target, err)
	}
	token, err := continuation.DecodeToken(parsed.Query().Get("page_token"))
	if err != nil {
		t.Fatalf("Link target %q names no page token that decodes: %v", target, err)
	}
	return next[0], token
}

func NextTargetOf(t testing.TB, resp *httptest.ResponseRecorder) (string, continuation.Token) {
	t.Helper()
	link, token := NextLinkOf(t, resp)
	return LinkTarget(link), token
}

func LinkTarget(link string) string {
	return strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`)
}

func ExpireContinuation(t *testing.T, database *store.Store, id uuid.UUID) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update issue_continuations set created_at = created_at - interval '1 hour', expires_at = created_at - interval '45 minutes'
		where id = $1::uuid`, id.String())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored expires_at of continuation %s into the past: %v (%d rows)", id, err, tag.RowsAffected())
	}
}
