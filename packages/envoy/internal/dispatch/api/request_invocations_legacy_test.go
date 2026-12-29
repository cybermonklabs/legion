package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestV1KeepsPlainKeysWhenInvocationHeadersArePresent(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "INVLEG", "Legacy key semantics")
	target := "/api/v1/issues/" + issue + "/comments"
	body := map[string]any{"body": "A v1 plain keyed comment."}
	first := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "first-call", strings.Repeat("a", 64), "note")
	if first.Code != http.StatusCreated || replayed(first) {
		t.Fatalf("first v1 write: %d %s", first.Code, first.Body)
	}
	again := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "other-call", "not-an-invocation-digest", "note")
	original, repeated := decodeBody[model.Comment](t, first), decodeBody[model.Comment](t, again)
	if again.Code != first.Code || !replayed(again) || repeated.ID != original.ID ||
		repeated.Body != original.Body || !repeated.Author.SameAs(original.Author) {
		t.Fatalf("v1 stopped addressing its plain key: %d %s, want the original comment replay", again.Code, again.Body)
	}
	if countRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("v1 invocation headers changed plain-key identity")
	}
	if countRows(t, database, `select count(*) from request_invocations`) != 0 {
		t.Fatal("v1 unexpectedly bound invocation metadata")
	}
}
