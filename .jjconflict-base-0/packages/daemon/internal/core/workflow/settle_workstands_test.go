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

// A settle-created handoff must preserve the report identity that a directly completed step carries.
// The settle's move on carries the report of the row its task waited on, the row's record among it
// (settleAttestations' move on), as a report's own move does: the owe of the next step names it.
// Task x implements, then tests; its implementer's row completed with record rec-x, and the settle
// moves x on to its tester.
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
