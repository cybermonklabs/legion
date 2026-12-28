package workflow_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
)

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

func TestSettleKeepsWaitingWhereTheRowIsNotCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c"}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("uncompleted row: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

func TestSettleKeepsWaitingWhereTheTaskHasNoRow(t *testing.T) {
	next, effects := workflow.Step(attestingTask(nil), workflow.NewSettle(300))
	if endsStepOf(effects, "x") || next.Tasks[0].Wait != workflow.WaitAttestation {
		t.Fatalf("no row: wait = %q, end_step of x = %v; want the task still waiting and no end_step; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

func TestSettleMovesOnWhereTheRowIsCompleted(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c", Completed: 200}}
	next, effects := workflow.Step(attestingTask(rows), workflow.NewSettle(300))
	if !endsStepOf(effects, "x") || next.Tasks[0].Wait == workflow.WaitAttestation {
		t.Fatalf("control: wait = %q, end_step of x = %v; want the task settled; effects = %+v",
			next.Tasks[0].Wait, endsStepOf(effects, "x"), effects)
	}
}

func TestTheSettlesMoveOnCarriesTheRowsRecord(t *testing.T) {
	rows := []workflow.Row{{Task: "x", Place: 1, Role: workflow.Implementer, Claim: "c", Commit: "h1", Record: "rec-x", Version: 1,
		Report: `{"x":1}`, Session: "s-x", Completed: 200}}
	s := attestingTask(rows)
	s.Tasks[0].Line = append(s.Tasks[0].Line, workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"})
	_, effects := workflow.Step(s, workflow.NewSettle(300))
	want := workflow.Handoff{Word: "implement", Version: 1, Role: workflow.Implementer, Session: "s-x", Head: "h1", Body: `{"x":1}`, Record: "rec-x"}
	for _, e := range effects {
		if e.Kind == workflow.EffectOweTask && e.Owe.Task == "x" && e.Owe.Place == 2 {
			if e.Owe.Report != want {
				t.Fatalf("the tester's owe carries %+v, want %+v", e.Owe.Report, want)
			}
			return
		}
	}
	t.Fatalf("the settle owed x's tester nothing; effects = %+v", effects)
}
