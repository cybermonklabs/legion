package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestGateResultsCarryTheCICase holds c-running-holder's gate cases (spec R12, "Not ready"): the
// results the gate hands the window (gateResultsOf) name a failing before_merge check whose run at
// the head has not concluded with the `ci` case not_completed (NotCompleted), so a running holder
// passes it, and never one whose run failed or beside a failure that stands for the check there.
// Each case records go-checks' runs at #70's head in the listener's CI record and delivers its
// settlement, so delivery derives the window's view of them (a queued or in-progress run, one that
// completed with no conclusion, a failure), and the window's snapshot of #70 is the one the merge
// bot reads; the snapshot reduction (mergebot.SnapshotChecksOf) hands it to the gate's read at that
// head (GateReader.ResultsAt), which lists no check run, for c1, a check CI proves from go-checks.
func TestGateResultsCarryTheCICase(t *testing.T) {
	t.Parallel()
	const actions, other = "15368", "5341240"
	for _, row := range []struct {
		name string
		// runs are go-checks' runs at the head, the newest last, each of its own App.
		runs []cistore.Check
		// waits is whether c1 waits for the CI of the head alone; reduced is how the snapshot
		// reduction carries go-checks to the gate.
		waits   bool
		reduced string
	}{
		{name: "in_progress_not_completed", runs: []cistore.Check{{Name: "go-checks", CheckRunID: 11, AppID: actions, Status: "in_progress"}},
			waits: true, reduced: "running"},
		{name: "completed_without_conclusion_not_completed", runs: []cistore.Check{{Name: "go-checks", CheckRunID: 11, AppID: actions, Status: "completed"}},
			waits: true, reduced: "unconcluded"},
		{name: "failed_is_not_waiting", runs: []cistore.Check{{Name: "go-checks", CheckRunID: 11, AppID: actions, Status: "completed", Conclusion: "failure"}},
			reduced: "failed"},
		{name: "failure_beside_unfinished_is_not_waiting", runs: []cistore.Check{
			{Name: "go-checks", CheckRunID: 11, AppID: other, Status: "completed", Conclusion: "failure"},
			{Name: "go-checks", CheckRunID: 12, AppID: actions, Status: "queued"}},
			reduced: "failed beside running"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gate, issue, h := newCICaseGateRig(t)
			head := h.Origin.SHA("p11")
			newest := row.runs[len(row.runs)-1]
			state := cistore.State{Number: "70", Checks: map[string]cistore.Check{"go-checks": newest}}
			for _, older := range row.runs[:len(row.runs)-1] {
				state.ChecksByApp = map[string]map[string]cistore.AppRun{"go-checks": {older.AppID: {
					CheckRunID: older.CheckRunID, Status: older.Status, Conclusion: older.Conclusion}}}
			}
			h.CI.Put(head, state)
			h.SettleAsRecorded(70, head)
			snapshot, err := delivery.NewAttributor().LoadEveryWindowSnapshot(t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Clock.Now())
			if err != nil {
				t.Fatalf("load the window's snapshot: %v", err)
			}
			i := slices.IndexFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 70 })
			if i < 0 {
				t.Fatalf("the window's snapshot holds no #70: %+v", snapshot.PullRequests)
			}
			checks := mergebot.SnapshotChecksOf(snapshot.PullRequests[i])
			failed, running, unconcluded := slices.Contains(checks.Failed, "go-checks"), slices.Contains(checks.Running, "go-checks"), slices.Contains(checks.Unconcluded, "go-checks")
			if want := map[string][3]bool{"running": {false, true, false}, "unconcluded": {false, false, true}, "failed": {true, false, false},
				"failed beside running": {true, true, false}}[row.reduced]; [3]bool{failed, running, unconcluded} != want {
				t.Fatalf("the snapshot reduction carries go-checks failed %t, running %t, unconcluded %t (%+v); want it %s", failed, running, unconcluded, checks, row.reduced)
			}
			results, err := gate.ResultsAt(t.Context(), issue, head, mergewindowtest.Repo, h.Origin.SHA("main"), 70, checks)
			if err != nil || !results.Read || !slices.Equal(results.Failing, []string{"c1"}) {
				t.Fatalf("the gate answers %+v (%v); want the results read, c1 failing", results, err)
			}
			var waiting, waitingRuns []string
			if row.waits {
				waiting, waitingRuns = []string{"c1"}, []string{"go-checks"}
			}
			if !slices.Equal(results.NotCompleted, waiting) || !slices.Equal(results.NotCompletedRuns, waitingRuns) {
				t.Fatalf("the gate hands over c1's ci case not_completed for %v, waiting for %v; want %v, waiting for %v",
					results.NotCompleted, results.NotCompletedRuns, waiting, waitingRuns)
			}
		})
	}
}

// newCICaseGateRig is the gate's read on the window's harness: issue's Verification document
// holds c1, a check CI proves from go-checks (ciEachHeadVerification), and #70 is its open pull
// request at the harness origin's p11, opened through delivery, so the window's snapshot of it is
// delivery's.
func newCICaseGateRig(t *testing.T) (*GateReader, string, *mergewindowtest.Harness) {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, served := resultsGitHubServed(t, map[string]bool{mergewindowtest.Repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "GATE", mergewindowtest.Repo, "The gate's ci case at a head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	h := mergewindowtest.NewHarness(t, database)
	head := h.Origin.SHA("p11")
	h.Open(70, issue.Key, head, "b70", "main")
	writeHead(t, database, mergewindowtest.Repo, 70, head, "open", issue.Key)
	deps := served.deps
	deps.GitHub = h.GitHubClient()
	return NewGateReader(deps, h.Evaluator.Worker), issue.Key, h
}
