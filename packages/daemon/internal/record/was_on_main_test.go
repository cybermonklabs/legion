package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The workflow core's observation that a task's work was on main (PlanTask.WasOnMain,
// plan_tasks.was_on_main) is written by MarkWasOnMain and stays while the row does: a second mark
// leaves it, a later version of the plan, which writes the task's row again, keeps it, and a carry
// that carries the run keeps it, while a copy that starts the plan fresh starts without it. A task
// the plan does not hold is refused. The control is the task before its mark, which reads as never
// observed on main.
func TestAnObservationOfWorkOnMainStaysWhileTheTaskRowDoes(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	observed := func(tx pgx.Tx, generation uint64) bool {
		t.Helper()
		task, ok := readPlan(t, tx, planIssue, generation).TaskOf("a")
		if !ok {
			t.Fatalf("the plan of %s at generation %d holds no task a", planIssue, generation)
		}
		return task.WasOnMain
	}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		if observed(tx, 1) {
			t.Fatal("task a reads as observed on main before any mark")
		}
		must(t, NewStore().MarkWasOnMain(ctx, tx, tasks[0].ID))
		must(t, NewStore().MarkWasOnMain(ctx, tx, tasks[0].ID))
		if !observed(tx, 1) {
			t.Fatal("task a reads as never observed on main after its mark")
		}
		v2, tasks2, steps2 := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
		putPlan(t, tx, v2, tasks2, steps2)
		if !observed(tx, 1) {
			t.Fatal("version 2 of the plan cleared task a's observation that its work was on main")
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if !observed(tx, 2) {
			t.Error("the carry with its run left task a never observed on main at generation 2, want the observation kept")
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))
		if observed(tx, 3) {
			t.Error("the fresh copy keeps task a's observation at generation 3, want a fresh row without it")
		}
		if err := NewStore().MarkWasOnMain(ctx, tx, TaskID{issue: planIssue, generation: 1, id: "z"}); err == nil {
			t.Error("a mark of task z, which the plan does not hold, answered no error, want it refused")
		}
	})
}
