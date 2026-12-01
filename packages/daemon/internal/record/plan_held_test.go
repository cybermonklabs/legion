package record

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldPlanTasks puts version 1 of the plan of planIssue at generation 1: task a running at its
// second step, task b waiting, and task c running at its first step, each with the steps
// implementer and reviewer.
func heldPlanTasks(t *testing.T, tx pgx.Tx) {
	t.Helper()
	v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{
		{Issue: planIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
		{Issue: planIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: TaskWaiting},
		{Issue: planIssue, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
	}
	var steps []PlanStep
	for _, task := range tasks {
		steps = append(steps,
			PlanStep{Issue: planIssue, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation"},
			PlanStep{Issue: planIssue, Generation: 1, Task: task.Task, Position: 2, Role: "reviewer", Type: "review"})
	}
	putPlan(t, tx, v, tasks, steps)
}

// refusedEach fails unless each write is refused, each in a transaction of its own so a refusal by
// the database leaves the next one a usable transaction. check names the constraint a write the
// database refuses must break ("" for a write the store refuses before it writes), and the
// refusal of a write the store refuses must name its task.
func refusedEach(t *testing.T, st *store.Store, writes []refusedWrite) {
	t.Helper()
	for _, write := range writes {
		err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return write.write(tx) })
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			t.Errorf("%s was written, want it refused", write.name)
		case write.check != "" && (!errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != write.check):
			t.Errorf("%s = %v, want the check %s to refuse it (23514)", write.name, err, write.check)
		case write.check == "" && !strings.Contains(err.Error(), "task "+write.task+" "):
			t.Errorf("%s = %v, want a refusal naming task %s", write.name, err, write.task)
		}
	}
}

// refusedWrite is one write refusedEach expects refused: its name in a failure, the task the
// store's refusal names, and the check the database refuses it by ("" for the store's refusal).
type refusedWrite struct {
	name, task, check string
	write             func(tx pgx.Tx) error
}

// A task is held where it stands, for the reason of its hold: a running task held as its owner
// escalated it keeps its place and reads held with that reason, and its release writes it running
// at the same place with no reason. A hold of a held task takes the new reason, as a failed claim
// its owner then escalates does, a stop of a held task ends the hold with it, and a move of a held
// task ends its hold's reason. A task that is not running or held, a hold for a stop's reason, a
// release of a task that is not held and a move into held are refused before anything is written,
// and the store itself refuses a hold reason on a task that is not held.
//
// The fault it catches is a hold or a release that moves the task (its control: a release that
// writes the task at the first place of its line, which fails on the place).
func TestAHeldTaskKeepsItsPlaceAndItsReason(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) { heldPlanTasks(t, tx) })
	second := TaskPlace{Kind: PlaceStep, Position: 2}
	refusedEach(t, st, []refusedWrite{
		{name: "a hold of a waiting task", task: "b", write: func(tx pgx.Tx) error {
			return NewStore().HoldTask(ctx, tx, planIssue, 1, "b", HoldEscalated)
		}},
		{name: "a hold for the reason of a stop", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().HoldTask(ctx, tx, planIssue, 1, "a", HoldTaskStopped)
		}},
		{name: "a hold of a task the plan does not hold", task: "z", write: func(tx pgx.Tx) error {
			return NewStore().HoldTask(ctx, tx, planIssue, 1, "z", "")
		}},
		{name: "a release of a running task", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().ReleaseTask(ctx, tx, planIssue, 1, "a")
		}},
		{name: "a move into held", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().MoveTask(ctx, tx, planIssue, 1, "a", second, TaskHeld)
		}},
		{name: "a hold reason on a running task", check: "plan_tasks_hold_reason_held_check", write: func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set hold_reason = 'escalated' where issue = $1 and task = 'a'`, planIssue)
			return err
		}},
	})

	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().HoldTask(ctx, tx, planIssue, 1, "a", HoldEscalated))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskHeld || a.Place != second || a.HoldReason != HoldEscalated {
			t.Fatalf("task a held as escalated reads %s at %+v for %q, want held at %+v for escalated", a.State, a.Place, a.HoldReason, second)
		}
		must(t, NewStore().ReleaseTask(ctx, tx, planIssue, 1, "a"))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskRunning || a.Place != second || a.HoldReason != "" {
			t.Fatalf("task a released reads %s at %+v for %q, want running at %+v for none", a.State, a.Place, a.HoldReason, second)
		}
		must(t, NewStore().HoldTask(ctx, tx, planIssue, 1, "a", ""))
		must(t, NewStore().HoldTask(ctx, tx, planIssue, 1, "a", HoldEscalated))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskHeld || a.HoldReason != HoldEscalated {
			t.Fatalf("task a held for a failed claim, then escalated, reads %s for %q, want held for escalated", a.State, a.HoldReason)
		}
		must(t, NewStore().StopTask(ctx, tx, planIssue, 1, "a", "the owner stopped it"))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskStopped || a.Place != second || a.HoldReason != "" || a.StoppedReason != "the owner stopped it" {
			t.Fatalf("held task a stopped reads %s at %+v for %q, stopped for %q; want stopped at %+v, no hold reason, for the stop's reason",
				a.State, a.Place, a.HoldReason, a.StoppedReason, second)
		}

		must(t, NewStore().HoldTask(ctx, tx, planIssue, 1, "c", HoldForChildren))
		must(t, NewStore().MoveTask(ctx, tx, planIssue, 1, "c", second, TaskRunning))
		if c := taskOf(t, tx, planIssue, 1, "c"); c.State != TaskRunning || c.Place != second || c.HoldReason != "" {
			t.Fatalf("held task c moved reads %s at %+v for %q, want running at %+v with no hold reason", c.State, c.Place, c.HoldReason, second)
		}
	})
}

// A hand-over that carries its run copies each task's hold with the rest of where it stands, since
// the run goes on there; the copy that starts the plan from its start holds no task.
func TestACarriedPlanKeepsEachTasksHold(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, NewStore().HoldTask(ctx, tx, planIssue, 1, "a", HoldEscalated))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))

		if a := taskOf(t, tx, planIssue, 2, "a"); a.State != TaskHeld || a.HoldReason != HoldEscalated || a.Place != (TaskPlace{Kind: PlaceStep, Position: 2}) {
			t.Fatalf("held task a carried reads %s at %+v for %q, want held at step 2 for escalated", a.State, a.Place, a.HoldReason)
		}
		for _, task := range []string{"a", "b", "c"} {
			if got := taskOf(t, tx, planIssue, 3, task); got.State != TaskWaiting || got.HoldReason != "" {
				t.Fatalf("task %s copied from its start reads %s for %q, want waiting with no hold", task, got.State, got.HoldReason)
			}
		}
	})
}
