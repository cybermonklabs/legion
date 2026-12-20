package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// attestingTask waits for attestation at its implementing place on an attesting plan, with the rows
// given. At a step that is not a review, the settle moves a task that implements on only where its
// work stands, once its row completed (doc.go, "To settle the attestations"); a Completed time of 0
// reads as not completed.
func attestingTask(rows []workflow.Row) workflow.State {
	return workflow.State{
		Issue: "LEG-7", Attests: true,
		Tasks: []workflow.Task{{
			ID: "x", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation,
			Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Implements: true}},
		}},
		Rows: rows,
	}
}

// waitingOnInput is attestingTask with no row, x needing y, which implements and still runs, so x's
// join is not ready.
func waitingOnInput() workflow.State {
	s := attestingTask(nil)
	s.Tasks[0].Needs = []string{"y"}
	s.Tasks = append(s.Tasks, workflow.Task{ID: "y", At: 1, State: workflow.TaskRunning,
		Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Implements: true}}})
	return s
}

func endsStepOf(effects []workflow.Effect, task string) bool {
	for _, effect := range effects {
		if effect.Kind == workflow.EffectEndStep && effect.Step.Task == task {
			return true
		}
	}
	return false
}

// A row that is claimed but not completed: the work at the implementer's step does not stand, so the
// settle leaves the task waiting for its attestation.
func TestSettleKeepsWaitingAnImplementingTaskAtItsStepWhoseRowIsNotCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c"}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("uncompleted row: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// No row at all for the task: the same, since no row completed it.
func TestSettleKeepsWaitingAnImplementingTaskAtItsStepWhereItHasNoRow(t *testing.T) {
	next, effects := workflow.Step(attestingTask(nil), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("no row: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// With no row and its join not ready, the settle leaves x waiting for its attestation too.
func TestSettleKeepsWaitingWhereTheTaskIsNotReady(t *testing.T) {
	next, effects := workflow.Step(waitingOnInput(), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("join not ready: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// The control of the waits above: the same task with its row completed does settle, so those checks
// fail for the reason they name and not because a settle never moves this task.
func TestSettleMovesOnWhereTheRowIsCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c", Completed: 200}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if !endsStepOf(effects, "x") || next.Tasks[0].Wait == workflow.WaitAttestation {
		t.Fatalf("completed row: wait = %q, end_step of x = %v; want the task settled; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}
