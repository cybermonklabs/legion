package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func gateReadState(oDone bool) workflow.State {
	impl := workflow.LineStep{Phase: workflow.Implementing, Role: workflow.Implementer, Implements: true}
	o := workflow.Task{ID: "o", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{impl}}
	if oDone {
		o.State = workflow.TaskDone
	}
	return workflow.State{
		Issue: "LEG-7", Generation: 1, Attests: true,
		Tasks: []workflow.Task{
			{ID: "m", At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation,
				Line: []workflow.LineStep{impl, {Phase: workflow.Merging, Role: workflow.Merger}}},
			o,
		},
		Rows: []workflow.Row{{Task: "m", Place: 1, Role: workflow.Implementer, Completed: 1}},
		Runs: []workflow.Run{{Task: "m", Place: 1, Role: workflow.Implementer, Entry: 1, Given: true}},
	}
}

func readsOf(effects []workflow.Effect, task string) int {
	n := 0
	for _, effect := range effects {
		if effect.Kind == workflow.EffectReadInputs && effect.Inputs.Task == task {
			n++
		}
	}
	return n
}

// A gate that another task keeps shut still asks the read m's attestation waits for: the read comes
// before the gate is read, not only where every other task is done.
func TestSettleAsksTheReadBeforeAShutGate(t *testing.T) {
	_, effects := workflow.Step(gateReadState(false), workflow.NewSettle(300))
	if got := readsOf(effects, "m"); got != 1 {
		t.Fatalf("gate shut by o: read_attestations of m = %d, want 1; effects = %+v", got, effects)
	}
}

// The control: with o done the gate is read and the read is asked, so the check above can fail for
// the reason it names and not because this state never asks a read.
func TestSettleAsksTheReadWhereEveryOtherTaskIsDone(t *testing.T) {
	_, effects := workflow.Step(gateReadState(true), workflow.NewSettle(300))
	if got := readsOf(effects, "m"); got != 1 {
		t.Fatalf("control, o done: read_attestations of m = %d, want 1; effects = %+v", got, effects)
	}
}
