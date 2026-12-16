package recordtest

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// PutPlan writes version v of a plan in tx, through records, with each of tasks standing where it
// says, by the writes that take a task there: the version gives every task waiting at no act with
// its text alone (record.Store.PutPlan, which refuses any other standing), then each task, in
// tasks' order, takes the move of its start (MoveTask, to running for a held task and a task
// stopped at a place, whose hold or stop is written last), the branch that start gives it
// (AssignTaskBranch), its counts of returns (PutReturnCounts), and its hold (HoldTask) or its stop
// (StopTask, which needs its StoppedReason). A task that already stands where tasks has it, as a
// task an earlier version gave can, is not moved. It refuses, naming the task, a standing those
// writes do not leave, so no test seeds a task where the daemon's own writes cannot put it. Each of
// tasks takes its stored identity. The test then writes the issue where its rows put it.
func PutPlan(ctx context.Context, tx pgx.Tx, records record.Store, v record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep) error {
	given := make([]record.PlanTask, len(tasks))
	for i, task := range tasks {
		given[i] = record.PlanTask{Issue: task.Issue, Generation: task.Generation, Task: task.Task, PlanVersion: task.PlanVersion,
			BlockText: task.BlockText, Needs: task.Needs, Merges: task.Merges, StepsByDefault: task.StepsByDefault, State: record.TaskWaiting}
	}
	if err := records.PutPlan(ctx, tx, v, given, steps); err != nil {
		return err
	}
	for i := range tasks {
		id, err := TaskOf(ctx, tx, records, tasks[i].Issue, tasks[i].Generation, tasks[i].Task)
		if err != nil {
			return err
		}
		tasks[i].ID = id
		if err := moveTaskTo(ctx, tx, records, tasks[i]); err != nil {
			return fmt.Errorf("put task %s of %s at generation %d where it stands: %w", tasks[i].Task, tasks[i].Issue, tasks[i].Generation, err)
		}
	}
	return nil
}

// moveTaskTo takes the stored task want names where want has it (PutPlan).
func moveTaskTo(ctx context.Context, tx pgx.Tx, records record.Store, want record.PlanTask) error {
	stands := func() (record.PlanTask, error) {
		stored, err := records.Plan(ctx, tx, want.Issue, want.Generation)
		if err != nil {
			return record.PlanTask{}, err
		}
		got, ok := stored.TaskOf(want.Task)
		if !ok {
			return record.PlanTask{}, fmt.Errorf("the plan holds no such task")
		}
		return got, nil
	}
	got, err := stands()
	if err != nil {
		return err
	}
	if sameStanding(got, want) {
		return nil
	}
	moved := want.State
	switch {
	case want.State == record.TaskHeld, want.State == record.TaskStopped && want.Place.Started():
		moved = record.TaskRunning
	case want.State == record.TaskStopped:
		moved = record.TaskWaiting
	}
	if err := records.MoveTask(ctx, tx, want.ID, want.Place, moved); err != nil {
		return err
	}
	if want.Branch != "" {
		if _, err := records.AssignTaskBranch(ctx, tx, want.ID); err != nil {
			return err
		}
	}
	if c := want.Counts; c.Pass != 0 || c.Rounds != 0 || c.ConflictRounds != 0 || len(c.BackwardMoves) != 0 || c.CapTold != 0 {
		if err := records.PutReturnCounts(ctx, tx, want.Issue, want.Generation, want.Task, c); err != nil {
			return err
		}
	}
	switch want.State {
	case record.TaskHeld:
		if err := records.HoldTask(ctx, tx, want.ID, want.HoldReason); err != nil {
			return err
		}
	case record.TaskStopped:
		if err := records.StopTask(ctx, tx, want.ID, want.StoppedReason); err != nil {
			return err
		}
	}
	if got, err = stands(); err != nil {
		return err
	}
	if !sameStanding(got, want) {
		return fmt.Errorf("its moves leave it standing as %+v, not %+v: no write of the daemon puts it there", got, want)
	}
	return nil
}

// sameStanding says whether got stands where want has it: every field of where a task stands and
// of what its walk keeps, an empty list or map read as none, as the store reads it back.
func sameStanding(got, want record.PlanTask) bool {
	standing := func(task record.PlanTask) (record.PlanTask, *time.Time) {
		since := task.StepWaitSince
		task.ID, task.Issue, task.Generation, task.Task, task.PlanVersion = record.TaskID{}, "", 0, "", 0
		task.BlockText, task.Needs, task.Merges, task.StepsByDefault, task.StepWaitSince = "", nil, false, false, nil
		if len(task.Counts.BackwardMoves) == 0 {
			task.Counts.BackwardMoves = nil
		}
		if len(task.JoinConflicts) == 0 {
			task.JoinConflicts = nil
		}
		if len(task.JoinedInputs) == 0 {
			task.JoinedInputs = nil
		}
		if len(task.JoinReported) == 0 {
			task.JoinReported = nil
		}
		return task, since
	}
	g, gotSince := standing(got)
	w, wantSince := standing(want)
	if (gotSince == nil) != (wantSince == nil) || gotSince != nil && !gotSince.Equal(*wantSince) {
		return false
	}
	return reflect.DeepEqual(g, w)
}
