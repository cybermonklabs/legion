package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A held task's late reports are refused whichever step they are of: in `implementer linter
// checker` the linter and the checker both run as step, and the owner stops task a at step 3, the
// checker's. The workflow core keeps no stopped state and reads a task the record holds stopped as
// held (workflowcore's line.go), so the phase the issue stands in, held, is a phase no role works.
//
// (a) The checker's report of the run the stop ended is refused HANDOFF_NOT_CURRENT_PHASE, naming
// the held phase, and moves nothing.
//
// (b) The linter's report of its step 2, a run that ended before the stop, is refused the same
// way, though its run ended before the hold and its step runs as step too: the rule reads the
// phase the issue stands in, not which step the stop ended. Each refusal moves nothing: the issue
// stands held for its stopped task, with its task as it stood.
func TestAHeldTasksLateReportsAreRefusedWhicheverStepTheyAreOf(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 3, map[string]string{"linter": "testing", "checker": "testing"}, "implementer", "linter", "checker")
	checker := seedPhaseWorker(t, pool, root.Key, "checker", "")
	linter := seedPhaseWorker(t, pool, root.Key, "linter", "")
	// Each of the two steps started in this run: its role's run holds the task of an entry
	// (record.RunEntry.Task), which is what makes a report of that run the report of a started
	// step (the workflow core's ranUnreported), as enter writes it. The checker's run of step 3, where the task stands,
	// is open, the one the stop ends; the linter's of step 2 ended before it (seedStandingEntry).
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: checker})
	seedStandingEntry(t, pool, root.Key, "checker", record.RunEntry{Entry: 1, Task: "check this change"}, stepClock)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "linter", Claim: linter})
	seedStandingEntry(t, pool, root.Key, "linter", record.RunEntry{Entry: 1, Task: "lint this change"}, stepClock)
	apply := applyFacts(t, pool, engine)
	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	stopped := &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped, Since: new(stepClock)}
	// The step a stop ended is no running step, so its role is read as the stop's of task a
	// (StoppedStepRole).
	stoppedRole := func(held record.Issue) claim.Role {
		t.Helper()
		var role claim.Role
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			role, err = StoppedStepRole(ctx, engine.store, tx, held, "a")
			return err
		})
		return role
	}
	if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, stopped) || stoppedRole(held) != "checker" {
		t.Fatalf("premise: %s after the stop stands in %s with hold %+v at the %q step, want held %+v at the checker's", root.Key, held.Phase, held.Hold, stoppedRole(held), stopped)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.Place != stepPlace(3) {
		t.Fatalf("premise: task a = %s at %+v, want stopped at step 3", task.State, task.Place)
	}

	t.Run("a: the checker's report of the run the stop ended is refused", func(t *testing.T) {
		before := reportedOf(t, pool, engine, root.Key, "checker", true)
		assertLateReport(t, pool, engine, "checker", complete(t, pool, engine, "checker-late", reportOf("checker", checker, "check-1")), "HANDOFF_NOT_CURRENT_PHASE",
			"the checker does not run phase held of LEGION-208; this completion changed nothing",
			"check-1", before)
	})

	t.Run("b: the linter's report of its step 2 is refused as the checker's is", func(t *testing.T) {
		before := reportedOf(t, pool, engine, root.Key, "linter", true)
		assertLateReport(t, pool, engine, "linter", complete(t, pool, engine, "linter-late", reportOf("linter", linter, "lint-1")), "HANDOFF_NOT_CURRENT_PHASE",
			"the linter does not run phase held of LEGION-208; this completion changed nothing",
			"lint-1", before)
	})
}
