package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// attestingTask waits for attestation at its implementing place on an attesting plan, with the rows
// given. doc.go:653: the settle of the attestations moves it on only where its work stands, which is
// "once its row completed, or on a reviewer's own approval"; doc.go:16 reads a Completed time of 0 as
// not completed.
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

func endsStepOf(effects []workflow.Effect, task string) bool {
	for _, effect := range effects {
		if effect.Kind == workflow.EffectEndStep && effect.Step.Task == task {
			return true
		}
	}
	return false
}

// A row that is claimed but not completed: the work does not stand, so the settle leaves the task
// waiting for its attestation.
func TestSettleKeepsWaitingWhereTheRowIsNotCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c"}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("uncompleted row: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// No row at all for the task: the same, since no row completed it and no reviewer approved it.
func TestSettleKeepsWaitingWhereTheTaskHasNoRow(t *testing.T) {
	next, effects := workflow.Step(attestingTask(nil), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("no row: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

// The control: the same task with its row completed does settle, so the check above can fail for the
// reason it names and not because a settle never moves this task.
func TestSettleMovesOnWhereTheRowIsCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c", Completed: 200}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if !endsStepOf(effects, "x") || next.Tasks[0].Wait == workflow.WaitAttestation {
		t.Fatalf("control: wait = %q, end_step of x = %v; want the task settled; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}
