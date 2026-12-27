package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// TestACloseRechecksItsChecksWhenItsIssueReopensBetweenItsTwoReads holds the close
// at the project's dependency lock, before its owner lock: a real reopen takes
// the owner lock but not the dependency lock, so it can commit in that gap.
func TestACloseRechecksItsChecksWhenItsIssueReopensBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, verdict, status string
		closed                bool
		closes                int64
	}{
		{name: "failing checks", verdict: "fail", status: "todo", closed: false, closes: 1},
		{name: "passing checks", verdict: "pass", status: "done", closed: true, closes: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.parentStatusRuleProjects = []string{"CLOSE"}
			handler, database, deps := newTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "Reopened while a close waits").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			closeCheckResult(t, handler, issue, "k1", row.verdict, fmt.Sprintf("%040d", 12))
			requireTaken(t, "close before learning the merge", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			closeCheckStoredMerge(t, database, issue)
			closeCheckStatus(t, database, issue, "done", true)

			hold := &lockstep.Hold{Name: "CLOSE's dependency lock"}
			lockstep.Begin(t, database, hold)
			if _, err := advisorystore.LockProjectIssueDependencies("CLOSE").Exec(t.Context(), hold.Tx); err != nil {
				t.Fatalf("hold %s: %v", hold.Name, err)
			}
			closing, closer := sendAlone(t, deps, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue,
				map[string]any{"status": "done"}, "alice").WithContext(t.Context()))
			requireQueuedBehind(t, hold, closer, closing, "the repeated close of "+issue)

			reopening, reopener := sendAlone(t, deps, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue,
				map[string]any{"status": "todo"}, "alice").WithContext(t.Context()))
			requireTaken(t, "reopen while the close waits", requireAnsweredWhileHeld(t, hold, reopener, reopening,
				"the reopen of "+issue), http.StatusOK)
			closeCheckStatus(t, database, issue, "todo", false)
			hold.Release()

			answer := awaitAnswer(t, closing, "the close after the reopen of "+issue)
			if row.closed {
				requireTaken(t, "close after reopening with passing checks", answer, http.StatusOK)
			} else {
				closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
			}
			closeCheckStatus(t, database, issue, row.status, row.closed)
			if closes := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); closes != row.closes {
				t.Errorf("issue.closed events on %s = %d, want %d", issue, closes, row.closes)
			}
		})
	}
}
