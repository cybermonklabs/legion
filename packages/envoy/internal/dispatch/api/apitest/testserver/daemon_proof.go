//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func StoredSteps(t *testing.T, database *store.Store, issue string) []workflowstore.StepRead {
	t.Helper()
	runs, err := workflowstore.IssueSteps(t.Context(), database.Pool, issue)
	if err != nil {
		t.Fatalf("read stored runs of %s: %v", issue, err)
	}
	return runs
}

func StoredStep(t *testing.T, database *store.Store, issue, id string) workflowstore.StepRead {
	t.Helper()
	for _, run := range StoredSteps(t, database, issue) {
		if run.ID == id {
			return run
		}
	}
	t.Fatalf("issue %s has no stored run %s", issue, id)
	return workflowstore.StepRead{}
}

func AssertProofTestPullRequest(t *testing.T, run workflowstore.StepRead) {
	t.Helper()
	if run.PullRequest == nil || run.PullRequest.Repo != "acme/widgets" || run.PullRequest.Number != 12 {
		t.Errorf("run %s names pull request %+v, want acme/widgets#12", run.ID, run.PullRequest)
	}
}

// ExpectStepProofRefusal holds response to 403 STEP_WRITER naming session and the proof it lacks.
func ExpectStepProofRefusal(t *testing.T, response *httptest.ResponseRecorder, session string) {
	t.Helper()
	code, reason := RefusalOf(t, response)
	lower := strings.ToLower(reason)
	if response.Code != http.StatusForbidden || code != contracts.StepWriterCode ||
		!strings.Contains(reason, session) ||
		!(strings.Contains(lower, "proof") || strings.Contains(lower, "must prove") || strings.Contains(lower, "does not prove")) {
		t.Errorf("status=%d code=%q reason=%q, want 403 STEP_WRITER naming the missing session proof for %s",
			response.Code, code, reason, session)
	}
}

func RequireStepWrite(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("write step: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func DaemonProofIssueEvents(t *testing.T, database *store.Store, issue string) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 or payload ->> 'issue' = $1`, issue)
}

func RequireUnchangedDaemonProofIssueEvents(t *testing.T, database *store.Store, issue string, before int64) {
	t.Helper()
	if after := DaemonProofIssueEvents(t, database, issue); after != before {
		t.Errorf("refused write changed issue %s event count from %d to %d", issue, before, after)
	}
}

// SetDaemonWriteTestProvenSessions turns the project's proven_sessions on when enabled, and checks
// the project lists the setting it should hold.
func SetDaemonWriteTestProvenSessions(t *testing.T, handler http.Handler, project string, enabled bool) {
	t.Helper()
	if enabled {
		response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/proven-sessions", nil, "alice")
		if !apitest.AnsweredProvenSessions(t, "enable proven sessions", http.StatusOK, response) {
			t.Fatal("project still has proven_sessions disabled")
		}
	}
	if got := apitest.ListedProvenSessions(t, handler, project); got != enabled {
		t.Fatalf("project proven_sessions=%t, want %t", got, enabled)
	}
}

// MarkRoleHolderUnproven stores the issue's holder session as one a daemon published without proof.
func MarkRoleHolderUnproven(t *testing.T, database *store.Store, issue, session string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update issue_role_session_holders set daemon_proven = false
		where issue_key = $1 and session = $2`, issue, session)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store %s's holder %s as published without proof: rows=%d, err=%v", issue, session, tag.RowsAffected(), err)
	}
}
