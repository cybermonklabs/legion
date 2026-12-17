package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version of the plan may change the steps of a running task that have not started, and
// who runs the running step's next attempt, its role's agent among it (design row 2,
// dispatch://INFRA-3570/artifact/design-2026-12-15-md, R16). The attempt that runs is never
// interrupted: the version starts and stops nothing of it, and its completion is taken as the
// attempt it is. So:
//   - task a, `implementer tester`, running at its implementer's step, takes version 2,
//     `implementer reviewer`: it stays at step 1, and its implementer's pass starts the reviewer
//     at step 2, and no tester;
//   - task a running at its tester's step takes version 2, `implementer tester:t2`: nothing of the
//     tester's attempt is started or stopped, the tester's fail is taken, and the next attempt of
//     step 2, after the implementer's pass, starts the agent of key t2;
//   - a version that changes a step that started, or the phase the running step runs as, is
//     refused naming the task, and writes nothing.
//
// The fault it catches is a running task whose plan no version changes but its text, which left
// its owner no way to fix a wrong role, model or agent but a stop (its control: RunningChange
// answering RunningTaskChanged for every change of the steps, under which both first cases are
// refused).
func TestALaterVersionChangesARunningTasksStepsThatHaveNotStartedAndItsNextAttempt(t *testing.T) {
	t.Parallel()
	t.Run("a step that has not started", func(t *testing.T) {
		pool, engine, key, gen := implementingTask(t)
		mustTake(t, "version 2 with step 2 changed", applyFacts(t, pool, engine)(planID(key, gen, 2),
			ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		if task := planStandingOf(t, pool, engine, key, gen).task(t); task.State != record.TaskRunning || task.Place != stepPlace(1) {
			t.Fatalf("task a after version 2 is %s at %+v, want running at step 1", task.State, task.Place)
		}

		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

		assertWalksAt(t, pool, engine, key, phase.Reviewing, stepPlace(2))
		if starts := roleStartsOf(t, pool, key, claim.RoleReviewer); len(starts) != 1 {
			t.Fatalf("the implementer's pass queued the reviewer's starts %+v, want one", starts)
		}
		if starts := roleStartsOf(t, pool, key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the implementer's pass queued the tester's starts %+v, want none: version 2 took the tester out", starts)
		}
	})

	t.Run("the running step's next attempt", func(t *testing.T) {
		pool, engine, key, gen := testingTask(t)
		testerStarts := len(roleStartsOf(t, pool, key, claim.RoleTester))
		outbox := planStandingOf(t, pool, engine, key, gen).outbox
		mustTake(t, "version 2 with the running step's agent changed", applyFacts(t, pool, engine)(planID(key, gen, 2),
			ownersPlan(t, key, gen, 2, givenTask(t, "Build the widget.", "implementer", "tester:t2"))))
		kept := planStandingOf(t, pool, engine, key, gen)
		if task := kept.task(t); task.State != record.TaskRunning || task.Place != stepPlace(2) {
			t.Fatalf("task a after version 2 is %s at %+v, want running at step 2", task.State, task.Place)
		}
		if got := superviseRowsOf(t, pool, key, "suspend"); len(got) != 0 || len(roleStartsOf(t, pool, key, claim.RoleTester)) != testerStarts || kept.outbox != outbox+1 {
			t.Fatalf("version 2 queued %d outbox rows (suspends %+v), want one, the plan node: the tester's attempt runs on", kept.outbox-outbox, got)
		}

		if result := applyFacts(t, pool, engine)("tester-fail", failedTest(t, key, 0, "test-1")); result.Refusal != nil {
			t.Fatalf("the tester's fail of the attempt version 1 started was refused: %+v", result.Refusal)
		}
		assertWalksAt(t, pool, engine, key, phase.Implementing, stepPlace(1))
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})

		// The tester's start of the attempt version 1 queued was never delivered, so the start of
		// the next attempt takes its place in the queue (record.Postgres.EnqueueStart).
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		steps := planStandingOf(t, pool, engine, key, gen).plan.Steps["a"]
		if len(starts) == 0 || len(steps) != 2 || steps[1].AgentKey != "t2" {
			t.Fatalf("the tester's starts after the return = %+v on the steps %+v, want one of the step of key t2", starts, steps)
		}
		if last := starts[len(starts)-1]; !strings.Contains(last.Task, "2 tester:t2") {
			t.Fatalf("the tester's start after the return = %+v, want its task to name step 2 as tester:t2", last)
		}
	})

	t.Run("a step that started, or the running step's phase", func(t *testing.T) {
		pool, engine, key, gen := testingTask(t)
		for i, steps := range [][]string{{"planner", "tester"}, {"implementer", "reviewer"}} {
			version := i + 2
			id := planID(key, gen, version)
			before := planStandingOf(t, pool, engine, key, gen)
			result := applyFacts(t, pool, engine)(id, ownersPlan(t, key, gen, version, givenTask(t, "Build the widget.", steps...)))
			assertPlanRefusal(t, pool, engine, key, gen, id, result, intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")}), before)
		}
	})
}

// A later version may give the running step's next attempt another role of the same phase (design
// row 2): task a, `implementer critic`, running at its critic's step, takes version 2,
// `implementer checker`, each a role of the plan of the type review, which runs as step. The
// critic's attempt runs on and is judged as the attempt it is, by the role of its own run: its fail
// is taken and moves the task back to its implementer, and the implementer's pass starts the
// checker at step 2.
//
// The fault it catches is a completion judged by the role the stored step names now, under which
// the critic's report moves nothing and no checker ever starts, so the task stands at step 2 with
// no worker (its control: TaskScope.worksStep answering the step's role alone).
func TestARenameOfTheRunningStepsRoleTakesItsAttemptAndStartsTheNewRoleNext(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	givenAs := func(version int, review string) intake.PlanGiven {
		given := ownersPlan(t, root.Key, root.Generation, version, givenTask(t, "Build the widget.", "implementer", review))
		given.Plan.Roles = []plan.PlanRole{{Name: review, Type: plan.TypeReview, Prompt: "Review the change."}}
		return given
	}
	mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), givenAs(1, "critic")))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reportsAtEntry(t, pool, engine, "implement-1", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitW, 0)
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	critic := roleEntryRowOf(t, pool, engine, root.Key, "critic")

	mustTake(t, "version 2, which renames the running step's role", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 2), givenAs(2, "checker")))
	if task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); task.State != record.TaskRunning || task.Place != stepPlace(2) {
		t.Fatalf("task a after version 2 is %s at %+v, want running at step 2", task.State, task.Place)
	}
	reportsAtEntry(t, pool, engine, "review-1", root.Key, root.Generation, "critic", "fail", stepCommitX, critic.Entry)
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))

	reportsAtEntry(t, pool, engine, "implement-2", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitY, 0)
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	starts := roleStartsOf(t, pool, root.Key, "checker")
	if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, "Step 2 of 2: checker.") {
		t.Fatalf("the checker's starts after the implementer's pass = %+v, want one whose task names step 2 as checker", starts)
	}
}

// implementingTask is LEGION-208 at generation 1 with version 1 of its plan, task a,
// `implementer tester`, running at its implementer's step: it answers the pool, the engine, the
// issue's key and its generation.
func implementingTask(t *testing.T) (*pgxpool.Pool, *Engine, string, uint64) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
		ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "tester"))))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	return pool, engine, root.Key, root.Generation
}

// testingTask is implementingTask with task a moved on to its tester's step, running there.
func testingTask(t *testing.T) (*pgxpool.Pool, *Engine, string, uint64) {
	t.Helper()
	pool, engine, key, gen := implementingTask(t)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, key, phase.Testing, stepPlace(2))
	return pool, engine, key, gen
}
