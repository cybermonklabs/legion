package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// attestingTask waits for attestation at its implementing place on an attesting plan, with the rows
// given. A task that implements is not held where its step's work does not stand: once its join is
// ready the settle moves it on, carrying its row's report, as it does where its row completed
// (doc.go, "To settle the attestations").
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

// A row that is claimed but not completed: the work does not stand, and the task implements, so the
// settle moves it on: its wait ends and its step's run ends.
func TestSettleMovesAnImplementingTaskOnWhereItsRowIsNotCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c"}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if !endsStepOf(effects, "x") || next.Tasks[0].Wait != "" {
		t.Fatalf("uncompleted row: wait = %q, end_step of x = %v; want no wait and x's step ended; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// No row at all for the task: the same, since the task implements.
func TestSettleMovesAnImplementingTaskOnWhereItHasNoRow(t *testing.T) {
	next, effects := workflow.Step(attestingTask(nil), workflow.NewSettle(300))
	if !endsStepOf(effects, "x") || next.Tasks[0].Wait != "" {
		t.Fatalf("no row: wait = %q, end_step of x = %v; want no wait and x's step ended; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// The control of the two above: with no row and its join not ready, the settle leaves x waiting for
// its attestation, so those checks fail for a settle that ends every wait.
func TestSettleKeepsWaitingWhereTheTaskIsNotReady(t *testing.T) {
	next, effects := workflow.Step(waitingOnInput(), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("join not ready: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// A completed row stands, and the settle moves the task on.
func TestSettleMovesOnWhereTheRowIsCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c", Completed: 200}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if !endsStepOf(effects, "x") || next.Tasks[0].Wait == workflow.WaitAttestation {
		t.Fatalf("completed row: wait = %q, end_step of x = %v; want the task settled; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}
