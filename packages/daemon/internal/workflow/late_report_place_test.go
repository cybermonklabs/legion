package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
// unreported (ranUnreported), so its report is taken as the late report of a run the daemon moved
// the issue on from: no refusal, and nothing moves.
//
// (c) lateReport itself, asked of each role as a report of the step the stop ended
// (stoppedStepReported), refuses the checker's and answers nil for the linter's: the linter's own
// place, step 2, is not where the task stopped (Walk.runPlace against Walk.Place).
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
	// step (ranUnreported), as enter writes it. The checker's run of step 3, where the task stands,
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
		assertLateReport(t, pool, engine, "checker", apply("checker-late", reportOf("checker", checker, "check-1")), "TASK_STOPPED",
			"task a of LEGION-208 was stopped by its owner. Step 3 (checker) has ended. This report moved nothing. dispatch steps --issue LEGION-208 shows how that run ended."+usedTail,
			"check-1", before)
	})

	t.Run("b: the linter's report of its step 2 is no report of the stopped step", func(t *testing.T) {
		issue, task := issueOf(t, pool, engine, root.Key), taskOf(t, pool, engine, root.Key)
		if result := apply("linter-late", reportOf("linter", linter, "lint-1")); result.Refusal != nil {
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

	t.Run("c: lateReport refuses the stopped step's report alone", func(t *testing.T) {
		lateOf := func(role claim.Role, token claim.Token) *intake.Refusal {
			t.Helper()
			var refusal *intake.Refusal
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				s, err := firstScope(ctx, tx, engine, *issue)
				if err != nil {
					return err
				}
				row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, role)
				if err != nil {
					return err
				}
				entry, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, role)
				if err != nil {
					return err
				}
				refusal = engine.lateReport(s, row, entry, intake.HandoffComplete{Issue: root.Key, Role: role, Claim: token, Generation: issue.Generation},
					phase.Step, stoppedStepReported)
				return nil
			})
			return refusal
		}
		// Both runs are unreported here (the checker's refused report kept its handoff record as the
		// last one alone, record.PhaseRow.LastHandoff), so only the place tells the two apart.
		if row := roleRowOf(t, pool, engine, root.Key, "checker"); row.Completed() {
			t.Fatalf("premise: the checker's row = %+v, want its run unreported", row)
		}
		if late := lateOf("checker", checker); late == nil || late.Code != "TASK_STOPPED" {
			t.Fatalf("lateReport of the checker's report = %+v, want TASK_STOPPED", late)
		}
		if late := lateOf("linter", linter); late != nil {
			t.Fatalf("lateReport of the linter's report = %+v, want nil: the linter's step 2 is not step 3, where the task stopped", late)
		}
	})
}

// A role that stands at two steps and is stopped at its later one. In `implementer checker reviewer
// checker` the checker runs steps 2 and 4, and the owner stops task a at step 4. Each step's run
// holds the entry its start raised (record.RunEntry): step 2's run ended at entry 2, and step 4's
// run, entry 4, is open until the stop ends it. The report of step 4 is the late report of the run
// the stop ended (lateReport reads the run by Walk.runPlace, the step the report is of), answered
// TASK_STOPPED. The report of step 2, a run the task left while the checker works the stopped step
// 4, is taken as a left phase and moves nothing (leftItsPhase): its report is recorded on step 2's
// row, the row of the run whose entry it serves (record.CompletionRow), and step 4's row, the run
// the stop ended, stays unreported.
func TestALateReportOfARoleStoppedAtItsLaterStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 4, map[string]string{"checker": "testing"}, "implementer", "checker", "reviewer", "checker")
	checker := seedPhaseWorker(t, pool, root.Key, "checker", "")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: checker, StepTask: "a", StepPlace: 2})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: checker, StepTask: "a", StepPlace: 4})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, checker,
		record.RunEntry{Entry: 2, Task: "check step 2"}, stepClock, false)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 4}, checker,
		record.RunEntry{Entry: 4, Task: "check step 4"}, stepClock.Add(time.Minute), true)
	apply := applyFacts(t, pool, engine)
	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.Place != stepPlace(4) {
		t.Fatalf("premise: task a = %s at %+v, want stopped at step 4", task.State, task.Place)
	}

	t.Run("the report of the stopped later step is late", func(t *testing.T) {
		before := reportedOf(t, pool, engine, root.Key, "checker", true)
		report := reportOf("checker", checker, "check-4")
		report.Entry = 4
		assertLateReport(t, pool, engine, "checker", apply("checker-step-4", report), "TASK_STOPPED",
			"task a of LEGION-208 was stopped by its owner. Step 4 (checker) has ended. This report moved nothing. dispatch steps --issue LEGION-208 shows how that run ended."+usedTail,
			"check-4", before)
	})

	t.Run("the report of the earlier step is taken as a left phase", func(t *testing.T) {
		issue, task := issueOf(t, pool, engine, root.Key), taskOf(t, pool, engine, root.Key)
		report := reportOf("checker", checker, "check-2")
		report.Entry = 2
		if result := apply("checker-step-2", report); result.Refusal != nil {
			t.Fatalf("the checker's report of its step 2 = %+v, want it taken: the stop ended step 4, so step 2 is a run the task left", result.Refusal)
		}
		if after := issueOf(t, pool, engine, root.Key); after.Phase != issue.Phase || !reflect.DeepEqual(after.Hold, issue.Hold) {
			t.Fatalf("the report of step 2 moved %s to %s with hold %+v, want it as it stood: %s with %+v", root.Key, after.Phase, after.Hold, issue.Phase, issue.Hold)
		}
		if after := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(after, task) {
			t.Fatalf("task a after the report of step 2 = %+v, want %+v as it stood", after, task)
		}
		rows := rolesRows(t, pool, root.Key, "checker")
		if step2 := rows[rowStep{"a", 2}]; step2.HandoffRecord != "check-2" {
			t.Fatalf("step 2's row after its report = %+v, want check-2 recorded, the step the report is of", step2)
		}
		if step4 := rows[rowStep{"a", 4}]; step4.Completed() {
			t.Fatalf("step 4's row after step 2's report = %+v, want it still unreported, the run the stop ended", step4)
		}
	})
}
