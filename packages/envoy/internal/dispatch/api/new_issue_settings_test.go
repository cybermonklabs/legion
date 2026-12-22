package api

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheNewIssueSettingsReadAnswersWhatTheDeploymentConfigured(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"", "from-the-bar"} {
		handler, _, _ := newTestServer(t, testServerOptions{newIssueLabel: label})
		v1 := decodeBody[map[string]string](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice"))
		if !maps.Equal(v1, map[string]string{"label": label, "session": ""}) {
			t.Errorf("v1 with label %q returned %+v, want the label and an empty session", label, v1)
		}
		v2 := decodeBody[map[string]string](t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/new-issue", nil, "alice"))
		if !maps.Equal(v2, map[string]string{"label": label}) {
			t.Errorf("v2 with label %q returned %+v, want only the label", label, v2)
		}
	}
}

func TestTheNewIssueSettingsTestHookReplacesTheLabel(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true, newIssueLabel: "from-the-bar"})

	for _, path := range []string{"/api/v1/settings/new-issue/_test", "/api/v2/_test/settings/new-issue"} {
		set := decodeBody[map[string]string](t, dispatchRequest(t, handler, http.MethodPost, path,
			map[string]string{"label": "typed"}, "alice"))
		if !maps.Equal(set, map[string]string{"label": "typed"}) {
			t.Errorf("%s returned %+v, want only the label", path, set)
		}
		obsolete := dispatchRequest(t, handler, http.MethodPost, path,
			map[string]string{"label": "ignored", "session": "sess-1"}, "alice")
		if obsolete.Code != http.StatusBadRequest || !strings.Contains(obsolete.Body.String(), "session") {
			t.Errorf("%s: obsolete session got status %d body %s, want 400 naming session", path, obsolete.Code, obsolete.Body.String())
		}
	}
	want := newIssueSettings{Label: "typed"}
	if read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read != want {
		t.Fatalf("the read after the hook = %+v, want %+v", read, want)
	}

	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": strings.Repeat("x", contracts.IssueLabelMax+1)}, "alice")
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_BODY" {
		t.Fatalf("a label no issue can carry: status=%d body=%s, want 400 INVALID_BODY", refused.Code, refused.Body.String())
	}
	if read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read != want {
		t.Fatalf("the read after the refusal = %+v, want it unchanged at %+v", read, want)
	}

	cleared := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": ""}, "alice"))
	if cleared.Label != "" {
		t.Fatalf("clearing the label returned %+v", cleared)
	}

	without := newTestHandler(t)
	missing := dispatchRequest(t, without, http.MethodPost, "/api/v1/settings/new-issue/_test",
		map[string]string{"label": "typed"}, "alice")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("the hook on a server without test hooks: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

func TestNewDepsRefusesNewIssueSettingsNoIssueCouldTake(t *testing.T) {
	t.Parallel()
	if _, err := NewDeps(DepsInput{NewIssueLabel: strings.Repeat("x", contracts.IssueLabelMax+1)}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_LABEL") {
		t.Fatalf("a label no issue may carry = %v, want it named", err)
	}
	deps, err := NewDeps(withDocumentService(t, DepsInput{NewIssueLabel: " from-the-bar "}))
	if err != nil || deps.NewIssueLabel != "from-the-bar" {
		t.Fatalf("label with blanks around it = %q, %v; want it trimmed", deps.NewIssueLabel, err)
	}
}
