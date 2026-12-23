package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A deployment that configured neither setting answers both empty, so the bar files an issue
// with no label and starts no conversation on it; one that configured both answers both.
func TestTheNewIssueSettingsReadAnswersWhatTheDeploymentConfigured(t *testing.T) {
	t.Parallel()
	bare := newTestHandler(t)
	if read := decodeBody[newIssueSettings](t, dispatchRequest(t, bare, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read.Label != "" || read.Session != "" {
		t.Fatalf("a deployment that configured neither = %+v, want both empty", read)
	}

	handler, _, _ := newTestServer(t, testServerOptions{newIssueLabel: "from-the-bar", newIssueSession: "sess-1"})
	read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice"))
	if read.Label != "from-the-bar" || read.Session != "sess-1" {
		t.Fatalf("configured settings read = %+v, want the label and the session", read)
	}
}

// A session id that is no session id, and a label longer than one an issue may carry, refuse
// startup rather than being carried as configuration no issue can ever take.
// If this test fails because it is brittle, delete it.
func TestNewDepsRefusesNewIssueSettingsNoIssueCouldTake(t *testing.T) {
	t.Parallel()
	if _, err := NewDeps(DepsInput{NewIssueSession: "two words"}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_SESSION") {
		t.Fatalf("a session that is no session id = %v, want it named", err)
	}
	if _, err := NewDeps(DepsInput{NewIssueLabel: strings.Repeat("x", contracts.IssueLabelMax+1)}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_LABEL") {
		t.Fatalf("a label no issue may carry = %v, want it named", err)
	}
	deps, err := NewDeps(withDocumentService(t, DepsInput{NewIssueLabel: " from-the-bar ", NewIssueSession: " sess-1 "}))
	if err != nil || deps.NewIssueLabel != "from-the-bar" || deps.NewIssueSession != "sess-1" {
		t.Fatalf("settings with blanks around them = %q, %q, %v; want them trimmed", deps.NewIssueLabel, deps.NewIssueSession, err)
	}
}
