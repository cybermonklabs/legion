package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

const toldOwner = "LEG-1/architect"
const toldImplementer = "LEG-7/implementer"

func toldRecordState(busy bool) workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: "LEG-7/planner"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: toldImplementer, Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: toldImplementer},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"},
	}
	other := workflow.TaskDone
	if busy {
		other = workflow.TaskRunning
	}
	return workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: toldOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 3, State: workflow.TaskRunning, RetroHeldTold: []string{"SIGNOFF_CHILD_OPEN"}},
			{ID: "m", At: 1, State: other,
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: toldImplementer, Implements: true}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: toldImplementer, Entry: 1, Given: true},
			{Task: "a", Place: 3, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true},
		},
		Rows: []workflow.Row{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Commit: "h0", Record: "rec-plan", Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: toldImplementer, Commit: "h2", Record: "rec-impl", Version: 1, Report: `{"head":"h2"}`, Session: "s-impl", Completed: 100},
		},
	}
}

// startRetro enters task a's retro from its testing pass, waiting first for its agent when busy and
// starting once the agent frees.
func startRetro(t *testing.T, busy bool) (workflow.State, []workflow.Effect) {
	t.Helper()
	s := toldRecordState(busy)
	pass := workflow.Report{Key: "tester-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"h2","verdict":"pass"}`, Write: workflow.WriteWritten,
		Record: "rec-test", Version: 1, Session: "s-tester"}
	s, effects := workflow.Step(s, workflow.NewReport(200, pass))
	if busy {
		if s.Tasks[0].At != 4 || s.Tasks[0].Wait != workflow.WaitAgent {
			t.Fatalf("task a = %+v, want its retro waiting for its agent; effects = %+v", s.Tasks[0], effects)
		}
		s.Tasks[1].State = workflow.TaskDone
		s, effects = workflow.Step(s, workflow.NewAgentAvailable(300, 3))
	}
	return s, effects
}

func owesRetro(effects []workflow.Effect) bool {
	for _, effect := range effects {
		if effect.Kind == workflow.EffectOweTask && effect.Owe.Task == "a" && effect.Owe.Place == 4 {
			return true
		}
	}
	return false
}

// A retro run that starts after waiting for its agent starts with no holds told, as doc.go's entry
// rule says ("at its retro, T's RetroHeldTold empties, since a new run of the retro begins"), so a
// hold in that run is told again.
func TestBusyRetroStartEmptiesToldRecord(t *testing.T) {
	next, effects := startRetro(t, true)
	if !owesRetro(effects) || len(next.Tasks[0].RetroHeldTold) != 0 {
		t.Fatalf("retro run started after its agent freed: retro owed = %v, told record = %v; want it owed with no holds told; effects = %+v",
			owesRetro(effects), next.Tasks[0].RetroHeldTold, effects)
	}
}

// The same retro with a free agent starts at once with its told record emptied.
func TestFreeRetroStartEmptiesToldRecord(t *testing.T) {
	next, effects := startRetro(t, false)
	if !owesRetro(effects) || len(next.Tasks[0].RetroHeldTold) != 0 {
		t.Fatalf("control: retro owed = %v, told record = %v; effects = %+v", owesRetro(effects), next.Tasks[0].RetroHeldTold, effects)
	}
}
