package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// twoStepsRoot and twoStepsKey are the tree and the member twoReviewerSteps seeds.
const twoStepsRoot, twoStepsKey = "LEGION-760", "LEGION-761"

// twoReviewerSteps seeds a running tree's member, LEGION-761, in reviewing and holding a slot,
// whose plan holds tasks a and b, `implementer reviewer` each, both at their reviewer's step, a's
// agent the reviewer and b's reviewer-2 (record.PlaceAgents: b's step runs on reviewer-2's own
// numbered claim), and c, which needs both and merges, waiting. The plan of two running tasks is
// stored directly, past the validator (plan.Supported), before the member's seed, which leaves it
// as it stands and writes no runs for it (seedPut). b's reviewer step has an open run on
// reviewer-2 whose start raised entry 5, "Review b.", an hour ago, and a's an open run on the
// reviewer's own claim whose start raised entry 3, "Review a.", two hours ago, so the role's newest
// entry (record.RoleEntryRun) is b's run's, while the role's first open step (workflow.OpenStepsOf,
// in task id order) is a's. Where uncounted, a's step has no run in the store, a run the release
// before this one started (workflow.Engine.OpenUncountedRuns). The reviewer's own claim, in own,
// was given entry 3; reviewer-2's, in second and suspended by by, was given nothing. It answers the
// two tokens.
func twoReviewerSteps(t *testing.T, pool *pgxpool.Pool, second supervise.ClaimState, by supervise.SuspendSource, uncounted bool) (claim.Token, claim.Token) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, twoStepsKey, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	own, numbered := agentToken(t, twoStepsKey, "reviewer"), agentToken(t, twoStepsKey, "reviewer-2")
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		v := record.PlanVersion{Issue: twoStepsKey, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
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
	})
	seedTreeAndMember(t, pool, twoStepsRoot, twoStepsKey, phase.Reviewing, 1, false)
	takeSlot(t, pool, twoStepsKey)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, twoStepsKey, 1, task); err != nil {
				t.Fatalf("give task %s of %s its branch: %v", task, twoStepsKey, err)
			}
		}
		// The open run of each reviewer step, under the claim its start ran it on, with the entry
		// that start raised at the moment it started.
		for _, run := range []struct {
			task    string
			token   claim.Token
			entry   record.RunEntry
			started time.Time
		}{
			{"a", own, record.RunEntry{Entry: 3, Task: "Review a."}, fixedNow.Add(-2 * time.Hour)},
			{"b", numbered, record.RunEntry{Entry: 5, Task: "Review b."}, fixedNow.Add(-time.Hour)},
		} {
			if run.task == "a" && uncounted {
				continue
			}
			started := run.started
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, twoStepsKey, 1, run.task), at, record.RunStart{Claim: run.token,
				StartedAt: started, Entry: run.entry,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: run.task, Step: at.Position, Kind: at.Kind, Agent: string(run.token), Generation: 1, StartedAt: &started}
				}}); err != nil {
				t.Fatalf("start the reviewer's run of task %s of %s: %v", run.task, twoStepsKey, err)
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
// task b's, on reviewer-2's claim, at b's entry 5 with the work b's run's start raised.
func wantsTheSecondStepsStart(t *testing.T, pool *pgxpool.Pool, numbered claim.Token, repair string) {
	t.Helper()
	starts := reviewerStartsOf(t, pool)
	if len(starts) != 1 || !strings.HasPrefix(starts[0], fmt.Sprintf("task b, claim %s, entry 5, ", numbered)) || !strings.Contains(starts[0], "Review b.") {
		t.Fatalf("%s queued the reviewer starts %q, want one: task b's, on %s, at entry 5 with b's run's work", repair, starts, numbered)
	}
}

// Each repair that starts or weighs a phase worker takes the claim of the step it starts, the
// claim of that step's open run (workflow.StepWorker over record.RunOfStep, on that step's scope),
// reads the entry from that run, and builds the start on it: admission's owed-entry repair, which
// keeps one owner for each open step (admit's phaseWorkersOf, resumeSlottedWorkers); the boot's
// resume of a suspended claim (workflow's suspendedPhaseOwners); the silence repair of a claim
// (workflow's phaseWorkerRecord); and the open of a run no start counted (workflow's upgradedStart),
// which names the claim the step's start runs on (record.StepRunClaim). The stored state is
// twoReviewerSteps': the reviewer's newest entry is b's run's, on reviewer-2, and the role's first
// open step is task a's, on the reviewer's own claim. The first three repairs reach reviewer-2,
// behind b's entry, and each sends it b's start: task b, reviewer-2, b's entry 5 and the work b's
// run's start raised. The fourth, where a's step has no run in the store, opens a's run on the
// reviewer's own claim, while b's open run is reviewer-2's.
//
// The fault each row catches is that repair read on the role's newest entry with the scope of the
// role's first open step (its control, one for each row: phaseWorkersOf naming each step's worker
// and entry by the role's run, record.RunOfRole or record.RoleEntryRun, on the first open step of
// its role; suspendedPhaseOwners the same; phaseWorkerRecord taking the role's first open step and
// its newest entry; upgradedStart naming the claim of the role's open run), under which that row's
// start is built on a's scope, on the reviewer's own claim, or a's run names reviewer-2, and only
// that row fails.
func TestEachRepairStartsTheStepOfItsOwnClaimAndRow(t *testing.T) {
	t.Parallel()
	silent := fixedNow.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name      string
		second    supervise.ClaimState
		by        supervise.SuspendSource
		uncounted bool
		repair    func(t *testing.T, pool *pgxpool.Pool, own, numbered claim.Token)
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
		{name: "the open of a run no start counted", second: supervise.StateIdle, uncounted: true,
			repair: func(t *testing.T, pool *pgxpool.Pool, own, _ claim.Token) {
				var opened []claim.Token
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := twoStepsEngine().OpenUncountedRuns(ctx, tx); err != nil {
						return err
					}
					open, err := record.NewStore().OpenRuns(ctx, tx, []string{twoStepsKey})
					for _, run := range open {
						if run.Ref.Place() == (record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}) {
							opened = append(opened, run.Claim)
						}
					}
					return err
				}); err != nil {
					t.Fatalf("open the uncounted runs: %v", err)
				}
				if len(opened) != 1 || opened[0] != own {
					t.Fatalf("the open runs of task a's reviewer step name %v, want one on %s, the claim of that step", opened, own)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			own, numbered := twoReviewerSteps(t, pool, tc.second, tc.by, tc.uncounted)
			tc.repair(t, pool, own, numbered)
		})
	}
}
