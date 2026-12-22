package daemon

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// openAt records key's pull request number, open at head, the head its checks settled on.
func openAt(ctx context.Context, tx pgx.Tx, records *record.Postgres, key string, number int, head string) error {
	return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: number,
		Branch: "legion/" + key, HeadSHA: head, CheckedHead: head, Failing: []string{}, Generation: 1})
}

// testerCompletes applies the tester's report of key's testing at head, its test record naming
// serial, as the completion route applies it (applyCompletion), under the claim the seeded run of
// the tester's step names (seedCheckStateIssue). It carries the verdict pass, as the route requires
// of every tester's report; the check states decide.
func testerCompletes(t *testing.T, w *workflowRuntime, key, head string, serial int64) {
	t.Helper()
	applyCompletion(t, w.pool, "test-complete:"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: projectTokens(t, "acme")(key, claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: head, HandoffRecord: "test-" + key,
		HandoffVersion: 1, StatesSerial: new(serial)},
		w.handlers...)
}

// The daemon's own engine reads every check at the testing move, those a CI job runs among them:
// engineConfig wires TestingLeavesCI false, since with the setting on a task whose steps after
// testing hold no review and no acceptance would end with no step reading the checks a CI job
// runs. ACME-1 is in testing on the daemon's engine; k1 and k2 read yes from the tester at its
// head, and k3, a check a CI job runs, reads no for its job's failure, or no for no result while
// its job goes on. The tester's report sends the issue back for the failure, starting the
// implementer once and the tester's notice naming k3 as the one check that does not pass, and
// waits for the job that goes on, the tester's notice naming k3 as the check whose state the move
// waits for, with no implementer started. The words of the move are the workflow core's own and
// are held by its tests. An engine wired to leave those checks out would send ACME-1 to review in
// both cases, and this test fails then, at its read of the phase.
func TestTheDaemonWiresTheTestingMoveToReadEveryCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		k3   intake.DispatchCheckState
		want phase.Phase
		// failing is each check the move back names as not passing, and waiting each check whose
		// state the move waits for: what the tester's phase-finished notice carries.
		failing []record.FailingCheck
		waiting []string
	}{
		{name: "k3's job failed", k3: intake.DispatchCheckState{Check: "k3", State: "no", Reason: "fail", CICase: "failure", Roles: []string{"ci"}},
			want: phase.Implementing, failing: []record.FailingCheck{{Check: "k3", State: "no", Reason: "fail"}}},
		{name: "k3's job goes on", k3: intake.DispatchCheckState{Check: "k3", State: "no", Reason: "no_result", CICase: "not_completed"},
			want: phase.Testing, waiting: []string{"k3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, w := checkStatesRig(t, &stateLogs{})
			engineCfg := engineConfig(config.Config{Project: "ACME"}, "", nil)
			// The rig's own repositories and clock, and no design gate on the root, beside the
			// daemon's wiring of the testing move.
			engineCfg.Repositories, engineCfg.Clock, engineCfg.Steps = testRepositories, catchUpClock, nil
			engine := workflow.New(record.NewStore(), engineCfg, quietLogger(), workflowtest.Core)
			w.engine, w.handlers = engine, []intake.Handler{engine}
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
					return err
				}
				return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
			})
			checkstatetest.Apply(t, pool, "ACME-1", "acme/widgets", statesHeadOne, 1, []intake.DispatchCheckState{
				{Check: "k1", State: "yes", Roles: []string{"tester"}}, {Check: "k2", State: "yes", Roles: []string{"tester"}}, tc.k3,
			}, w.handlers...)
			testerCompletes(t, w, "ACME-1", statesHeadOne, 3)
			if got := readIssue(t, pool, "ACME-1").Phase; got != tc.want {
				t.Fatalf("ACME-1 stands in %s after its tester's report, want %s: the daemon's testing move reads k3, a check a CI job runs", got, tc.want)
			}

			var told []record.Notice
			for _, notice := range noticesOfKind(t, pool, "ACME-1", "phase-finished") {
				if notice.Role == claim.RoleTester {
					told = append(told, notice)
				}
			}
			if len(told) != 1 || told[0].Head != statesHeadOne || !reflect.DeepEqual(told[0].Failing, tc.failing) || !slices.Equal(told[0].Waiting, tc.waiting) {
				t.Fatalf("the tester's phase-finished notices of ACME-1 = %+v, want one at %s naming the failing checks %+v and the checks the move waits for %v",
					told, statesHeadOne, tc.failing, tc.waiting)
			}
			var tasks []string
			for _, start := range startRequestsOf(t, pool, "ACME-1") {
				if start.Role == claim.RoleImplementer {
					tasks = append(tasks, start.Task)
				}
			}
			if tc.waiting != nil {
				if told[0].WaitsFor != "checks" || len(tasks) != 0 {
					t.Fatalf("the move waits for %q and starts the implementer with %q, want it to wait for the checks %v and start no implementer: the move waits for k3's job",
						told[0].WaitsFor, tasks, tc.waiting)
				}
				return
			}
			if len(tasks) != 1 {
				t.Fatalf("the implementer's starts of ACME-1 carry the tasks %q, want one: the move back for k3", tasks)
			}
		})
	}
}
