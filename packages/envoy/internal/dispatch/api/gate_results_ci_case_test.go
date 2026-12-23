package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestGateResultsCarryTheCICase holds c-running-holder's gate cases (spec R12, "Not ready"): the
// results the gate hands the window (gateResultsOf) name a failing before_merge check whose run at
// the head has not concluded with the `ci` case not_completed (NotCompleted), so a running holder
// passes it, and never one whose run failed or beside a failure that stands for the check there.
// Each case seeds #70's checks at its head as the window's snapshot holds them, its runs before
// the snapshot reduction (mergebot.SnapshotChecksOf), and reads c1, a check CI proves from the run
// go-checks, through the gate's read at that head (GateReader.ResultsAt), which lists no check run.
func TestGateResultsCarryTheCICase(t *testing.T) {
	t.Parallel()
	const actions, other int64 = 15368, 5341240
	for _, row := range []struct {
		name string
		// runs are go-checks' runs at the head; failed and running are the window's lists of the
		// head's checks as delivery derives them from those runs (windowCheckResults).
		runs            []mergewindow.CheckRun
		failed, running []string
		// waits is whether c1 waits for the CI of the head alone; reduced is how the snapshot
		// reduction carries go-checks to the gate: running, unconcluded, failed or failed beside a
		// running run.
		waits   bool
		reduced string
	}{
		{name: "in_progress_not_completed", runs: []mergewindow.CheckRun{{Name: "go-checks", App: actions, Running: true}},
			running: []string{"go-checks"}, waits: true, reduced: "running"},
		{name: "completed_without_conclusion_not_completed", runs: []mergewindow.CheckRun{{Name: "go-checks", App: actions}},
			running: []string{"go-checks"}, waits: true, reduced: "unconcluded"},
		{name: "failed_is_not_waiting", runs: []mergewindow.CheckRun{{Name: "go-checks", App: actions, Conclusion: "failure", Failed: true}},
			failed: []string{"go-checks"}, reduced: "failed"},
		{name: "failure_beside_unfinished_is_not_waiting", runs: []mergewindow.CheckRun{{Name: "go-checks", App: actions, Running: true},
			{Name: "go-checks", App: other, Conclusion: "failure", Failed: true}}, failed: []string{"go-checks"}, reduced: "failed beside running"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ciEachHeadVerification)
			pr := gatePullRequest(r.issue, headCommit, 70)
			pr.CheckRuns = append([]mergewindow.CheckRun{{Name: mergebot.CIOKCheck, App: actions, Conclusion: "success"}}, row.runs...)
			pr.FailedChecks, pr.RunningChecks = row.failed, row.running
			checks := mergebot.SnapshotChecksOf(pr)
			failed, running, unconcluded := slices.Contains(checks.Failed, "go-checks"), slices.Contains(checks.Running, "go-checks"), slices.Contains(checks.Unconcluded, "go-checks")
			if want := map[string][3]bool{"running": {false, true, false}, "unconcluded": {false, false, true}, "failed": {true, false, false},
				"failed beside running": {true, true, false}}[row.reduced]; [3]bool{failed, running, unconcluded} != want {
				t.Fatalf("the snapshot reduction carries go-checks failed %t, running %t, unconcluded %t (%+v); want it %s", failed, running, unconcluded, checks, row.reduced)
			}
			results, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
			if err != nil || !results.Read || !slices.Equal(results.Failing, []string{"c1"}) {
				t.Fatalf("the gate answers %+v (%v); want the results read, c1 failing", results, err)
			}
			var waiting []string
			if row.waits {
				waiting = []string{"c1"}
			}
			if !slices.Equal(results.NotCompleted, waiting) {
				t.Fatalf("the gate hands over c1's ci case not_completed for %v; want %v", results.NotCompleted, waiting)
			}
		})
	}
}
