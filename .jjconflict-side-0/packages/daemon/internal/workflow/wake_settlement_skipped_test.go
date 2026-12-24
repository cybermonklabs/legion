package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
			task := wakeStarts(t, rig.pool)[0].Task
			if strings.Contains(task, `skipped "daemon-go"`) || strings.Contains(task, "no failed or cancelled check") {
				t.Fatalf("the woken role's task = %q, want daemon-go named failed and not skipped: its skipped run ran nothing", task)
			}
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
