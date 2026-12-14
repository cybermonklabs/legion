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

// A stopped task's late report is the report of the step the stop ended alone, read by place and
// never by phase: in `implementer linter checker` the linter and the checker both run as step, and
// the owner stops task a at step 3, the checker's.
//
// (a) The checker's report of the run the stop ended is refused TASK_STOPPED
// (intake.LateReportOfStoppedTask), names step 3, moves nothing, and keeps its handoff record as
// the checker's last one.
//
// (b) The linter's report of its step 2, a run that ended before the stop, is no report of the
// stopped step, though its step runs as step too: it is not refused TASK_STOPPED, and it moves
// nothing, the issue held for its stopped task as before. The linter works no step of the held
// phase (record.WorkingRoles names the checker, whose step the stop ended), and its step 2 ran
// unreported (the workflow core's ranUnreported), so its report is taken as the late report of a run the daemon moved
// the issue on from: no refusal, and nothing moves.
func TestALateReportOfAStoppedTaskIsTheStoppedStepsAlone(t *testing.T) {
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
		assertLateReport(t, pool, engine, "checker", complete(t, pool, engine, "checker-late", reportOf("checker", checker, "check-1")), "TASK_STOPPED",
			"task a of LEGION-208 was stopped by its owner. Step 3 (checker) has ended. This report moved nothing. dispatch steps --issue LEGION-208 shows how that run ended.",
			"check-1", before)
	})

	t.Run("b: the linter's report of its step 2 is no report of the stopped step", func(t *testing.T) {
		issue, task := issueOf(t, pool, engine, root.Key), taskOf(t, pool, engine, root.Key)
		if result := complete(t, pool, engine, "linter-late", reportOf("linter", linter, "lint-1")); result.Refusal != nil {
			t.Fatalf("the linter's report of its step 2 = %+v, want it taken: the stop ended step 3, the checker's, so it is no report of the stopped step", result.Refusal)
		}
		if after := issueOf(t, pool, engine, root.Key); after.Phase != issue.Phase || !reflect.DeepEqual(after.Hold, issue.Hold) || !reflect.DeepEqual(after.Running, issue.Running) {
			t.Fatalf("the linter's report moved %s to %s with hold %+v and running steps %+v, want it as it stood: %s with hold %+v and running steps %+v",
				root.Key, after.Phase, after.Hold, after.Running, issue.Phase, issue.Hold, issue.Running)
		}
		if after := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(after, task) {
			t.Fatalf("task a after the linter's report = %+v, want %+v as it stood", after, task)
		}
	})
}
