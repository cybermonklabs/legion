package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// With graph-only CI a pull_request run skips a job that a dispatched run of the same head ran and
// failed, and GitHub can give the skipped run the higher id. A worker woken by the settlement that
// reports the skipped run is told the check failed: its task names the checks failing as the record
// reads them once the settlement applied, which the CI message names too, and not the settlement's
// own lists, which name no check failed and the check skipped. That holds where the daemon took
// the failure from an earlier settlement of the head, and where the listener's record kept the
// failed run beside the skipped one and the settlement names it in concluded_runs.
//
// Negative control: before the wake read the record's lists, the task of both rows named no check
// that did not pass and daemon-go skipped, a skipped check that ran nothing on this head.
func TestTheWakeTaskNamesACheckFailingUnderANewerSkippedRunFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		prior record.PullRequest
		older []record.AttemptRun
	}{
		{"the daemon took the failure from an earlier settlement", record.PullRequest{CheckedHead: "head1", Generation: 1, Snapshot: "head1-1",
			CheckRuns: []record.AttemptRun{
				{Name: "build", ID: 1, Head: "head1", Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
				{Name: "daemon-go", ID: 10, Head: "head1", Conclusion: record.RunFailed, GitHubConclusion: "failure"},
			},
			Failing: []string{"daemon-go"}, Cancelled: []string{}}, nil},
		{"the listener kept the failure beside the skipped run", record.PullRequest{Failing: []string{}},
			[]record.AttemptRun{{Name: "daemon-go", ID: 10, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			pr := tc.prior
			pr.State, pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.HeadSHA = record.PullRequestOpen, "LEGION-208", "sjawhar/legion", 42, "legion/LEGION-208", "head1"
			seedPR(t, rig.pool, pr)
			fact := settlement("head1")
			fact.Generation, fact.Snapshot = 2, "head1-2"
			fact.CheckRuns = []record.AttemptRun{wordedRun("build", 1, "success"), skippedRun("daemon-go", 20)}
			fact.Concluded = tc.older
			rig.apply("settled", fact)
			want := texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: "LEGION-208"}, Wake: pods.WakeChecks,
				PullRequest: "sjawhar/legion#42", Head: "head1", Phase: phase.Implementing, NotPassed: []texts.CheckConclusion{failed("daemon-go")},
				Passed: new(1), ListPassed: texts.ListPassed("sjawhar/legion", 42), StoppedBy: StoppedByRelease.word()}
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks)
			if task := wakeStarts(t, rig.pool)[0].Task; task != taskText(want) {
				t.Fatalf("the woken role's task =\n%s\nwant daemon-go named failed and not skipped, its skipped run having run nothing:\n%s", task, taskText(want))
			}
			if got := recordedPR(t, rig.pool, "LEGION-208"); !slices.Equal(got.Failing, []string{"daemon-go"}) {
				t.Fatalf("the record reads %q failing, want daemon-go", got.Failing)
			}
		})
	}
}

// The engine reads the pull request from the store for each settlement and writes it back, so the
// verdict of a check whose newest run GitHub skipped (record.AttemptRun.Verdict) must survive the
// pull request's row: after a failure at run 200 and a skipped run at 300, an older run at 100 that
// passed, reported by a settlement newer for another check, leaves the check failing in the record
// the roles' lines are read from; so does an older concluded pass after a concluded failure.
//
// Negative control: at e772cc04 the older pass cleared the failure in both rows.
func TestTheStoredRecordKeepsAFailureAnOlderPassReportsAfter(t *testing.T) {
	t.Parallel()
	lint := wordedRun("lint", 11, "success")
	of := func(generation int64, runs []record.AttemptRun, failing []string, concluded ...record.AttemptRun) intake.PullRequestChecks {
		fact := settlement("head1", failing...)
		fact.Generation, fact.Snapshot = generation, fmt.Sprintf("head1-%d", generation)
		fact.CheckRuns, fact.Concluded = runs, concluded
		return fact
	}
	for _, tc := range []struct {
		name  string
		facts []intake.PullRequestChecks
	}{
		{"an older pass in a settlement newer for another check", []intake.PullRequestChecks{
			of(1, []record.AttemptRun{wordedRun("daemon-go", 200, "failure"), lint}, []string{"daemon-go"}),
			of(2, []record.AttemptRun{skippedRun("daemon-go", 300), lint}, nil),
			of(3, []record.AttemptRun{wordedRun("daemon-go", 100, "success"), wordedRun("lint", 400, "success")}, nil),
		}},
		{"a concluded pass older than a concluded failure", []intake.PullRequestChecks{
			of(1, []record.AttemptRun{skippedRun("daemon-go", 300), lint}, nil,
				record.AttemptRun{Name: "daemon-go", ID: 200, Conclusion: record.RunFailed, GitHubConclusion: "failure"}),
			of(2, []record.AttemptRun{skippedRun("daemon-go", 300), lint}, nil,
				record.AttemptRun{Name: "daemon-go", ID: 100, Conclusion: record.RunSucceeded, GitHubConclusion: "success"}),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWakeRig(t)
			for i, fact := range tc.facts {
				rig.apply(fmt.Sprintf("settled-%d", i+1), fact)
				if got := recordedPR(t, rig.pool, "LEGION-208"); got.Generation != fact.Generation || !slices.Equal(got.Failing, []string{"daemon-go"}) {
					t.Fatalf("after settlement %d the record stands at generation %d reading %q failing, want %d and daemon-go",
						i+1, got.Generation, got.Failing, fact.Generation)
				}
			}
		})
	}
}
