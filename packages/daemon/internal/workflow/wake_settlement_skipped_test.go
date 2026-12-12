package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// With graph-only CI a pull_request run skips a job that a dispatched run of the same head ran and
// failed, and GitHub can give the skipped run the higher id. A worker woken by the settlement that
// reports the skipped run is told the check failed: its task names the checks failing as the record
// reads them once the settlement applied, which the CI message names too, and not the settlement's
// own lists, which name no check failed and the check skipped. That holds where the daemon took
// the failure from an earlier settlement of the head, and where the listener's record kept the
// failed run beside the skipped one and the settlement names it in concluded_runs.
//
// Negative control: before the wake read the record's lists, the task of both rows said
// `head1 had no failed or cancelled check; skipped "daemon-go": a skipped check ran nothing on
// this head`.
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
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1 failed daemon-go")
			if task := wakeStarts(t, rig.pool)[0].Task; strings.Contains(task, `skipped "daemon-go"`) || strings.Contains(task, "no failed or cancelled check") {
				t.Fatalf("the woken role's task = %q, want daemon-go named failed and not skipped: its skipped run ran nothing", task)
			}
			if got := recordedPR(t, rig.pool, "LEGION-208"); !slices.Equal(got.Failing, []string{"daemon-go"}) {
				t.Fatalf("the record reads %q failing, want daemon-go", got.Failing)
			}
		})
	}
}
