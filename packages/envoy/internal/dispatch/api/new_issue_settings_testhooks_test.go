//go:build testhooks

package api

import (
	"net/http"
	"testing"
)

// The test hook replaces both on the process it reaches, so a browser test can read the bar with
// a session configured and then with it cleared; a session that is no session id is refused and
// changes nothing. Without the hook mounted the route is not there at all.
func TestTheNewIssueSettingsTestHookReplacesThem(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true, newIssueLabel: "from-the-bar", newIssueSession: "sess-1"})

	set := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": "typed", "session": "sess-2"}, "alice"))
	if set.Label != "typed" || set.Session != "sess-2" {
		t.Fatalf("the hook answered %+v, want what it was given", set)
	}
	if read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read != set {
		t.Fatalf("the read after the hook = %+v, want %+v", read, set)
	}

	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": "typed", "session": "not a session id"}, "alice")
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_BODY" {
		t.Fatalf("a session that is no session id: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read != set {
		t.Fatalf("the read after the refusal = %+v, want it unchanged at %+v", read, set)
	}

	// The hook clears the session, which is the state the bar says no conversation was started in.
	cleared := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": "typed", "session": ""}, "alice"))
	if cleared.Session != "" || cleared.Label != "typed" {
		t.Fatalf("the cleared session = %+v, want the label alone", cleared)
	}

	without := newTestHandler(t)
	missing := dispatchRequest(t, without, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": "typed"}, "alice")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("the hook on a server without test hooks: status=%d body=%s", missing.Code, missing.Body.String())
	}
}
