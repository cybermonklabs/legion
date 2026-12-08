package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// twoStepsRoot and twoStepsKey are the tree and the member twoReviewerSteps seeds.
const twoStepsRoot, twoStepsKey = "LEGION-760", "LEGION-761"

// twoReviewerSteps seeds a running tree's member, LEGION-761, in reviewing and holding a slot,
// whose plan holds tasks a and b, `implementer reviewer` each, both at their reviewer's step, a's
// on the reviewer's own claim and b's on reviewer-2's (record.PlanStep.RunsAsAgent), and c, which
// needs both and merges, waiting. The plan of two running tasks is stored directly, past the
// validator (plan.Supported). a's reviewer row is on entry 3 and names no claim; b's names
// reviewer-2 on entry 5, so the role's newest row (record.PhaseRowOf) is b's, while the role's first
// open step (workflow.OpenStepsOf, in task id order) is a's. The reviewer's own claim, in own, was
// given entry 3; reviewer-2's, in second and suspended by by, was given nothing. It answers the
// two tokens.
func twoReviewerSteps(t *testing.T, pool *pgxpool.Pool, second supervise.ClaimState, by supervise.SuspendSource) (claim.Token, claim.Token) {
	t.Helper()
	seedTreeAndMember(t, pool, twoStepsRoot, twoStepsKey, phase.Reviewing, 1, false)
	takeSlot(t, pool, twoStepsKey)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, twoStepsKey, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	own, numbered := agentToken(t, twoStepsKey, "reviewer"), agentToken(t, twoStepsKey, "reviewer-2")
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		v := record.PlanVersion{Issue: twoStepsKey, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		tasks := []record.PlanTask{
			{Issue: twoStepsKey, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning, Place: at},
			{Issue: twoStepsKey, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning, Place: at},
			{Issue: twoStepsKey, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: record.TaskWaiting, Needs: []string{"a", "b"},
				Merges: true},
		}
		step := func(task string, position int, role string, agent claim.Agent) record.PlanStep {
			return record.PlanStep{Issue: twoStepsKey, Generation: 1, Task: task, Position: position, Role: role,
				Type: plan.BuiltinRoles()[role].Type, Agent: agent}
		}
		steps := []record.PlanStep{
			step("a", 1, "implementer", "implementer"), step("a", 2, "reviewer", "reviewer"),
			step("b", 1, "implementer", "implementer-2"), step("b", 2, "reviewer", "reviewer-2"),
			step("c", 1, "implementer", "implementer-3"),
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", twoStepsKey, err)
		}
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, twoStepsKey, 1, task); err != nil {
				t.Fatalf("give task %s of %s its branch: %v", task, twoStepsKey, err)
			}
		}
		for _, row := range []record.PhaseRow{
			{Issue: twoStepsKey, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: 3, EntryTask: "Review a.",
				EntryRaisedAt: fixedNow.Add(-2 * time.Hour)},
			{Issue: twoStepsKey, Role: claim.RoleReviewer, Claim: numbered, StepTask: "b", StepPlace: 2, Entry: 5, EntryTask: "Review b.",
				EntryRaisedAt: fixedNow.Add(-time.Hour)},
		} {
			if err := records.PutPhase(ctx, tx, row); err != nil {
				t.Fatalf("seed the reviewer's row of task %s of %s: %v", row.StepTask, twoStepsKey, err)
			}
		}
	})
	putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, own, claim.RoleReviewer, 1, supervise.StateIdle, "")
	markGivenEntry(t, pool, own, 3)
	putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, numbered, claim.RoleReviewer, 1, second, by)
	return own, numbered
}

// twoStepsEngine is the workflow engine of these repairs, of the test project.
func twoStepsEngine() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow }}, nil)
}

// reviewerStartsOf is each start of the reviewer of twoStepsKey the outbox holds, as its task, the
// claim it starts (record.SuperviseRequest.ClaimOf), its entry and its text.
func reviewerStartsOf(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var named []string
	for _, start := range roleStarts(t, pool, twoStepsKey, claim.RoleReviewer) {
		token, err := start.ClaimOf("legion", twoStepsKey)
		if err != nil {
			t.Fatalf("the claim a start of %s names: %v", twoStepsKey, err)
		}
		named = append(named, fmt.Sprintf("task %s, claim %s, entry %d, %q", start.PlanTask, token, start.Entry, start.Task))
	}
	return named
}

// wantsTheSecondStepsStart fails unless the outbox holds one start of the reviewer of twoStepsKey:
// task b's, on reviewer-2's claim, at b's entry 5 with b's row's work.
func wantsTheSecondStepsStart(t *testing.T, pool *pgxpool.Pool, numbered claim.Token, repair string) {
	t.Helper()
	starts := reviewerStartsOf(t, pool)
	if len(starts) != 1 || !strings.HasPrefix(starts[0], fmt.Sprintf("task b, claim %s, entry 5, ", numbered)) || !strings.Contains(starts[0], "Review b.") {
		t.Fatalf("%s queued the reviewer starts %q, want one: task b's, on %s, at entry 5 with b's row's work", repair, starts, numbered)
	}
}

// Each repair that starts or weighs a phase worker takes the claim of the step it starts, through
// record.StepWorkerAt (workflow.ScopeWorker on that step's scope), reads the row from that scope,
// and builds the start on it (workflow.OpenStepWorkers): admission's owed-entry repair, which keeps
// one owner for each open step (admit's phaseWorkersOf, resumeSlottedWorkers); the boot's resume of
// a suspended claim (workflow's suspendedPhaseOwners); the silence repair of a claim (workflow's
// phaseWorkerRecord); and the open of a run no start counted (workflow's upgradedStart). The stored
// state is twoReviewerSteps': the reviewer's newest row is task b's, on reviewer-2, and the role's
// first open step is task a's, on the reviewer's own claim. The first three repairs reach
// reviewer-2, behind b's entry, and each sends it b's start: task b, reviewer-2, b's entry 5 and
// b's row's work. The fourth names a's run's agent, the reviewer's own claim.
//
// The fault each row catches is that repair read on the role's newest row with the scope of the
// role's first open step (its control, one for each row: phaseWorkersOf naming each
// step's worker and row by record.WorkerClaim and record.PhaseRowOf on the first open step of its
// role; suspendedPhaseOwners the same; phaseWorkerRecord taking the role's first open step and its
// row now; upgradedStart naming record.WorkerClaim), under which that row's start is built on a's
// scope, on the reviewer's own claim, or a's run names reviewer-2, and only that row fails.
func TestEachRepairStartsTheStepOfItsOwnClaimAndRow(t *testing.T) {
	t.Parallel()
	silent := fixedNow.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name   string
		second supervise.ClaimState
		by     supervise.SuspendSource
		repair func(t *testing.T, pool *pgxpool.Pool, own, numbered claim.Token)
	}{
		{name: "admission's owed-entry repair", second: supervise.StateIdle,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				tick(t, pool, quiet(t, 2), "converge-two-steps")
				wantsTheSecondStepsStart(t, pool, numbered, "admission's owed-entry repair")
			}},
		{name: "the boot's resume of a suspended claim", second: supervise.StateSuspended, by: supervise.SuspendedByDaemon,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				if _, err := intake.ApplyFact(context.Background(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, twoStepsEngine()); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				wantsTheSecondStepsStart(t, pool, numbered, "the boot's resume")
			}},
		{name: "the silence repair of a claim", second: supervise.StateReady,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				steppedAt(t, pool, numbered, silent)
				fact := intake.WorkerSilent{Issue: twoStepsKey, Role: claim.RoleReviewer, Claim: numbered, Generation: 1, LastStep: silent, Bound: silenceBound}
				if _, err := intake.ApplyFact(context.Background(), pool, "supervise", "worker-silent-two-steps", fact, twoStepsEngine()); err != nil {
					t.Fatalf("apply the silence of %s: %v", numbered, err)
				}
				wantsTheSecondStepsStart(t, pool, numbered, "the silence repair")
			}},
		{name: "the open of a run no start counted", second: supervise.StateIdle,
			repair: func(t *testing.T, pool *pgxpool.Pool, own, _ claim.Token) {
				var agent string
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := twoStepsEngine().OpenUncountedRuns(ctx, tx); err != nil {
						return err
					}
					run, err := record.NewStore().StepStarts(ctx, tx, twoStepsKey, record.StepPlace{Task: "a", Kind: "step", Place: 2})
					agent = run.Agent
					return err
				}); err != nil {
					t.Fatalf("open the uncounted runs: %v", err)
				}
				if agent != string(own) {
					t.Fatalf("the uncounted run of task a's reviewer step names %q, want %s, the claim of that step", agent, own)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			own, numbered := twoReviewerSteps(t, pool, tc.second, tc.by)
			tc.repair(t, pool, own, numbered)
		})
	}
}
