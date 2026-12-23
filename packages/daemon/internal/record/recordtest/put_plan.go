package recordtest

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// givenFields are the fields of a record.PlanTask a plan's version gives, with its identity; every
// other field is where the task stands or what its walk keeps, which the task's writes leave.
var givenFields = []string{"ID", "Issue", "Generation", "Task", "PlanVersion", "BlockText", "Needs", "Merges", "StepsByDefault"}

// PutPlan writes version v of a plan in tx, through records, with each of tasks standing where it
// says, by the daemon's own writes. The version gives every task waiting at no act with its text
// alone (record.Store.PutPlan). Then each task, in tasks' order, that stands anywhere else is taken
// there as the daemon takes it:
//   - a task at a place starts at its first step through the store's one write of a start
//     (record.Store.StartTask: its branch, its move and, where it joins its needs, its step's wait
//     for the join), and that join ends (record.Store.EndJoin, with the conflicts and the unmerged
//     branch the task names and, in a run that takes task attestations, the joined head and inputs
//     it names, which such a run's join end always writes), unless the task's step waits for its
//     join (record.StepWaitJoin); it writes the heads of its passes (record.Store.PassStep),
//     moves to its place, writes its counts (PutReturnCounts), and is held, stopped or left
//     where it stands;
//   - a task at no act that is stopped, done or left is stopped or moved there.
//
// A task is passed only where the move to done leaves it so (record.DoneState), and it names heads
// only in a run that takes task attestations, which alone writes them.
// An attested non-merging task that started and is given as done stands after final attestation:
// the fixture writes passed before done, but does not create or check attestation evidence.
// Tests of that decision must submit the evidence and let the workflow finish the task.
//
// The start refuses a task whose need has not finished its own steps, as the daemon's start does, so
// tasks puts each need before the task that needs it. Each field of where a task stands that tasks
// leaves unset takes what those writes leave, and each it sets must be what they leave: PutPlan
// refuses, naming the task and the field, a standing the daemon's writes do not leave. Each of tasks
// then holds the task as stored, its identity and its branch with it. A task that already stands
// where tasks has it, as a task an earlier version gave can, is written nothing.
func PutPlan(ctx context.Context, tx pgx.Tx, records record.Store, v record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep) error {
	given := make([]record.PlanTask, len(tasks))
	for i, task := range tasks {
		given[i] = record.PlanTask{Issue: task.Issue, Generation: task.Generation, Task: task.Task, BlockID: task.BlockID, PlanVersion: task.PlanVersion,
			BlockText: task.BlockText, Needs: task.Needs, Merges: task.Merges, StepsByDefault: task.StepsByDefault, State: record.TaskWaiting}
	}
	if err := records.PutPlan(ctx, tx, v, given, steps); err != nil {
		return err
	}
	return PutTasks(ctx, tx, records, v.GivenAt, tasks)
}

// PutTasks takes each of tasks, tasks of a plan the store holds already, where it says, in tasks'
// order, by the writes PutPlan makes after its version, a start's wait beginning at at: so a test
// whose daemon moves come between a version and the starts writes those moves, then the starts. A
// task that waits or was stopped and stands at a place starts there again through the store's one
// write of a start, and a running task named waiting or stopped at no act goes back there as the
// daemon's wait at no act moves it, and stops there where the test says. It refuses what PutPlan
// refuses, and each of tasks then holds the task as stored.
func PutTasks(ctx context.Context, tx pgx.Tx, records record.Store, at time.Time, tasks []record.PlanTask) error {
	for i := range tasks {
		got, err := putTask(ctx, tx, records, at, tasks[i])
		if err != nil {
			return fmt.Errorf("put task %s of %s at generation %d where it stands: %w", tasks[i].Task, tasks[i].Issue, tasks[i].Generation, err)
		}
		tasks[i] = got
	}
	return nil
}

// putTask takes the stored task want names where want has it (PutTasks), a start's wait beginning at
// at, and answers it as stored.
func putTask(ctx context.Context, tx pgx.Tx, records record.Store, at time.Time, want record.PlanTask) (record.PlanTask, error) {
	got, err := storedTask(ctx, tx, records, want)
	if err != nil || unlike(got, want) == "" {
		return got, err
	}
	id := got.ID
	stored, err := records.Plan(ctx, tx, want.Issue, want.Generation)
	if err != nil {
		return got, err
	}
	merging, _ := stored.MergingTask()
	doneState := record.DoneState(stored.TaskAttestations, want.Task == merging)
	steps := stored.Steps[want.Task]
	newPass := want.PassedHead != "" && want.PassedHead != got.PassedHead
	laterPass := want.StepWait != record.StepWaitJoin && passedALaterStep(want, steps)
	switch {
	case want.State == record.TaskPassed && doneState != record.TaskPassed:
		return got, fmt.Errorf("the daemon's move to done leaves the task done, not passed, outside a run that takes task attestations or for the task that merges (State)")
	case stored.TaskAttestations && want.State.StepsPassed() && want.Place.Kind == record.PlaceStep &&
		(len(steps) == 0 || want.Place.Position != steps[len(steps)-1].Position):
		return got, fmt.Errorf("a task that passed its steps stands at its final step or a later place (Place)")
	case !stored.TaskAttestations && want.PassedHead != "":
		return got, fmt.Errorf("a run that takes no task attestations writes no passed head (PassedHead)")
	case !stored.TaskAttestations && want.JoinedHead != "":
		return got, fmt.Errorf("a run that takes no task attestations writes no joined head (JoinedHead)")
	case newPass && want.StepWait == record.StepWaitJoin:
		return got, fmt.Errorf("a step waiting for its join cannot yet pass (PassedHead)")
	case newPass && !pastItsPass(want, steps):
		return got, fmt.Errorf("the task has not reached the pass that records its head (PassedHead)")
	case newPass && want.JoinedHead != "" && want.JoinedHead != want.PassedHead && !laterPass:
		return got, fmt.Errorf("a later pass can change the joined head only after the task's final step (JoinedHead)")
	}
	joinHead := want.JoinedHead
	if joinHead == "" || laterPass && newPass {
		// The fixture names the final head. Use the implementation head when it also has
		// to construct the earlier join, before that final pass happened.
		joinHead = want.PassedHead
	}
	switch {
	case want.Place.Started():
		if got.State == record.TaskWaiting || got.State == record.TaskStopped {
			since := at
			if want.StepWaitSince != nil {
				since = *want.StepWaitSince
			}
			attempt, err := records.StartTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, since)
			if err != nil {
				return got, err
			}
			switch {
			case attempt > 0 && want.StepWait == record.StepWaitJoin && unset(reflect.ValueOf(want.WaitedStart)):
				return got, fmt.Errorf("the daemon's start that waits for its join keeps what it would have told (WaitedStart)")
			case attempt > 0 && want.StepWait == record.StepWaitJoin:
				err = records.KeepWaitedStart(ctx, tx, want.Issue, want.Generation, want.Task, want.WaitedStart)
			case attempt > 0:
				err = endJoin(ctx, tx, records, want, joinHead)
			}
			if err != nil {
				return got, err
			}
		} else if got.State == record.TaskRunning && got.StepWait == record.StepWaitJoin && want.StepWait != record.StepWaitJoin {
			if err := endJoin(ctx, tx, records, want, joinHead); err != nil {
				return got, err
			}
		}
		moved := want.State
		if moved == record.TaskHeld || moved == record.TaskStopped {
			moved = record.TaskRunning
		}
		if got, err = storedTask(ctx, tx, records, want); err != nil {
			return got, err
		}
		if want.PassedHead != "" && want.PassedHead != got.PassedHead {
			if err := records.PassStep(ctx, tx, want.Issue, want.Generation, want.Task, want.PassedHead, true); err != nil {
				return got, err
			}
			got.PassedHead, got.JoinedHead = want.PassedHead, want.PassedHead
		}
		if want.JoinedHead != "" && want.JoinedHead != got.JoinedHead && got.PassedHead != "" && laterPass {
			if err := records.PassStep(ctx, tx, want.Issue, want.Generation, want.Task, want.JoinedHead, false); err != nil {
				return got, err
			}
		}
		if moved == record.TaskDone && doneState == record.TaskPassed && !got.State.StepsPassed() {
			if err := records.MoveTask(ctx, tx, id, want.Place, record.TaskPassed); err != nil {
				return got, err
			}
			got.Place, got.State = want.Place, record.TaskPassed
		}
		if got.Place != want.Place || got.State != moved {
			if err := records.MoveTask(ctx, tx, id, want.Place, moved); err != nil {
				return got, err
			}
		}
		switch want.State {
		case record.TaskHeld:
			err = records.HoldTask(ctx, tx, id, want.HoldReason)
		case record.TaskStopped:
			err = records.StopTask(ctx, tx, id, want.StoppedReason)
		}
	case want.State == record.TaskWaiting || want.State == record.TaskStopped:
		if got.State == record.TaskRunning || got.State == record.TaskHeld {
			// A task goes back to waiting at no act as the daemon's wait at no act moves it
			// (workflow's waitAtNoAct), and a stop at no act stops it there.
			err = records.MoveTask(ctx, tx, id, want.Place, record.TaskWaiting)
		}
		if err == nil && want.State == record.TaskStopped {
			err = records.StopTask(ctx, tx, id, want.StoppedReason)
		}
	case want.State != record.TaskWaiting && want.State != "":
		err = records.MoveTask(ctx, tx, id, want.Place, want.State)
	}
	if err != nil {
		return got, err
	}
	if c := want.Counts; c.Pass != 0 || len(c.BackwardMoves) != 0 {
		if err := records.PutReturnCounts(ctx, tx, want.Issue, want.Generation, want.Task, c); err != nil {
			return got, err
		}
	}
	if got, err = storedTask(ctx, tx, records, want); err != nil {
		return got, err
	}
	if stored.TaskAttestations && got.PassedHead == "" && pastItsPass(got, steps) {
		return got, fmt.Errorf("a run that takes task attestations writes the head of the pass of the task's last implementation step on the way past it (record.Store.PassStep), which names no passed head here (PassedHead)")
	}
	if field := unlike(got, want); field != "" {
		return got, fmt.Errorf("the daemon's writes leave its %s as %v, not %v (%s)", field, fieldOf(got, field), fieldOf(want, field), field)
	}
	return got, nil
}

// pastItsPass says whether task, whose steps are steps, stands past the pass the daemon records the
// head of in a run that takes task attestations (workflow's pass of a step): its own steps passed,
// at a place after its steps, or at a step after its last of the type implementation
// (record.StepOfPlace of the retro).
func pastItsPass(task record.PlanTask, steps []record.PlanStep) bool {
	if task.State.StepsPassed() || task.Place.Started() && task.Place.Kind != record.PlaceStep {
		return true
	}
	last, implements := record.StepOfPlace(steps, record.TaskPlace{Kind: record.PlaceRetro})
	return implements && task.Place.Kind == record.PlaceStep && task.Place.Position > last.Position
}

// passedALaterStep says whether the task has passed its final step after an earlier implementation
// step passed. That final pass can change the joined head without advancing the passed head.
func passedALaterStep(task record.PlanTask, steps []record.PlanStep) bool {
	if task.Place.Kind == record.PlaceStep {
		if !task.State.StepsPassed() || len(steps) == 0 || task.Place.Position != steps[len(steps)-1].Position {
			return false
		}
	} else if !task.Place.Started() {
		return false
	}
	last, implements := record.StepOfPlace(steps, record.TaskPlace{Kind: record.PlaceRetro})
	return implements && last.Position < steps[len(steps)-1].Position
}

// endJoin ends the join of the task want names as the daemon's join end does (record.Store.EndJoin):
// with the conflicts and the unmerged branch want names and, in a run that takes task attestations,
// with head and the passed heads of the needs it read (record.StoredPlan.JoinInputs). Want may name
// only as they are, or, where GitHub refused a merge or a branch did not merge, as the ones the
// join's head contains (the outbox's join drops each input the head does not hold). Such a run's
// join ends only once each need has passed, as the daemon's join end waits for (workflow's
// taskJoined, which joins again where a need has not).
func endJoin(ctx context.Context, tx pgx.Tx, records record.Store, want record.PlanTask, head string) error {
	stored, err := records.Plan(ctx, tx, want.Issue, want.Generation)
	if err != nil {
		return err
	}
	end := record.JoinEnd{Conflicts: want.JoinConflicts, Unmerged: want.JoinUnmerged}
	if stored.TaskAttestations {
		inputs, ready := stored.JoinInputs(want.Task)
		partial := len(want.JoinConflicts) > 0 || want.JoinUnmerged
		switch {
		case !ready:
			return fmt.Errorf("the daemon's join ends only once each need of the task has passed, with its passed head (JoinedInputs)")
		case head == "":
			return fmt.Errorf("the end of a join in a run that takes task attestations writes the head the join left (JoinedHead)")
		case want.JoinedInputs != nil && !maps.Equal(want.JoinedInputs, inputs) && !(partial && within(want.JoinedInputs, inputs)):
			return fmt.Errorf("the daemon's join end reads its needs' passed heads %v, not %v (JoinedInputs)", inputs, want.JoinedInputs)
		}
		end.Head, end.Inputs = head, inputs
		if partial && want.JoinedInputs != nil {
			end.Inputs = want.JoinedInputs
		}
	}
	return records.EndJoin(ctx, tx, want.Issue, want.Generation, want.Task, end)
}

// within says whether each input of part stands in whole with the same head.
func within(part, whole map[string]string) bool {
	for id, head := range part {
		if known, ok := whole[id]; !ok || known != head {
			return false
		}
	}
	return true
}

// storedTask is the task want names as records reads it in tx.
func storedTask(ctx context.Context, tx pgx.Tx, records record.Store, want record.PlanTask) (record.PlanTask, error) {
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

// unlike names the first field of where a task stands in which got is not where want has it, and
// "" where none is: its state and its place always, waiting at no act where want names none, and
// each other field want sets. An empty list or map is unset except for an explicit JoinedInputs map.
func unlike(got, want record.PlanTask) string {
	if want.State == "" {
		want.State = record.TaskWaiting
	}
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := range w.NumField() {
		name := w.Type().Field(i).Name
		if slices.Contains(givenFields, name) {
			continue
		}
		if name == "JoinedInputs" {
			if want.JoinedInputs != nil && !maps.Equal(got.JoinedInputs, want.JoinedInputs) {
				return name
			}
			continue
		}
		wf, gf := w.Field(i), g.Field(i)
		if name != "State" && name != "Place" && unset(wf) {
			continue
		}
		if unset(wf) && unset(gf) {
			continue
		}
		if wt, ok := wf.Interface().(*time.Time); ok {
			if gt, _ := gf.Interface().(*time.Time); gt == nil || wt == nil || !gt.Equal(*wt) {
				return name
			}
			continue
		}
		if !reflect.DeepEqual(gf.Interface(), wf.Interface()) {
			return name
		}
	}
	return ""
}

// unset says whether v is its zero value, an empty list or map counted as one.
func unset(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	case reflect.Struct:
		for i := range v.NumField() {
			if !unset(v.Field(i)) {
				return false
			}
		}
		return true
	}
	return v.IsZero()
}

// fieldOf is the field of task named name.
func fieldOf(task record.PlanTask, name string) any {
	return reflect.ValueOf(task).FieldByName(name).Interface()
}
