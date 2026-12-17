package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// With graph-only CI a pull_request run skips a job that a dispatched run of the same head ran and
// failed, and GitHub can give the skipped run the higher id. The CI message of the settlement that
// reports the skipped run tells the worker the check failed: it names the checks failing as the
// record reads them once the settlement applied, and not the settlement's own lists, which name no
// check failed and the check skipped. That holds where the daemon took the failure from an earlier
// settlement of the head, and where the listener's record kept the failed run beside the skipped
// one and the settlement names it in concluded_runs.
func TestTheCIMessageNamesACheckFailingUnderANewerSkippedRunFailed(t *testing.T) {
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
<<<<<<< ours
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1 failed daemon-go")
			task := wakeStarts(t, rig.pool)[0].Task
			if strings.Contains(task, `skipped "daemon-go"`) || strings.Contains(task, "no failed or cancelled check") {
				t.Fatalf("the woken role's task = %q, want daemon-go named failed and not skipped: its skipped run ran nothing", task)
||||||| base
			oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1 failed daemon-go")
			if task := wakeStarts(t, rig.pool)[0].Task; strings.Contains(task, `skipped "daemon-go"`) || strings.Contains(task, "no failed or cancelled check") {
				t.Fatalf("the woken role's task = %q, want daemon-go named failed and not skipped: its skipped run ran nothing", task)
=======
			implementer := string(wakeToken(t, claim.RoleImplementer))
			var told []string
			for _, message := range roleMessagesOf(t, rig.pool, "LEGION-208") {
				if message.Role == implementer {
					told = append(told, message.Body)
				}
			}
			if len(told) != 1 || !strings.Contains(told[0], `"daemon-go" failed`) || strings.Contains(told[0], `"daemon-go" skipped`) {
				t.Fatalf("the implementer is told %q, want one line naming daemon-go failed and not skipped: its skipped run ran nothing", told)
>>>>>>> theirs
			}
			// The list names the run that failed, whose log holds the failure, and not the newer
			// skipped run, which ran nothing.
			checks, _, _, _ := readListed(t, task)
			if i := slices.IndexFunc(checks, func(c listedCheck) bool { return c.name == "daemon-go" }); i < 0 || checks[i].run != 10 {
				t.Fatalf("the task lists the checks %+v, want daemon-go with its failed run 10", checks)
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
