package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func retroAgentFixture() (workflow.State, workflow.Report) {
	const owner = "LEG-1/architect"
	const implementer = "LEG-7/implementer"
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: "LEG-7/planner"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: implementer, Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: implementer},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"},
	}
	state := workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: owner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 3, State: workflow.TaskRunning},
			{ID: "m", At: 1, State: workflow.TaskRunning,
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: implementer, Implements: true}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: implementer, Entry: 1, Given: true},
			{Task: "a", Place: 3, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true},
		},
		Rows: []workflow.Row{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Commit: "h0", Record: "rec-plan", Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: implementer, Commit: "h2", Record: "rec-impl", Version: 1, Report: `{"head":"h2"}`, Session: "s-impl", Completed: 100},
		},
	}
	pass := workflow.Report{Key: "tester-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"h2","verdict":"pass"}`,
		Record: "rec-test", Version: 1, Session: "s-tester"}
	return state, pass
}

// A child that opens while the retro waits for its agent holds the retro when the agent frees.
func TestBusyRetroReentryHoldsForOpenChild(t *testing.T) {
	state, pass := retroAgentFixture()
	waiting, effects := workflow.Step(state, workflow.NewReport(200, pass))
	if waiting.Tasks[0].At != 4 || waiting.Tasks[0].Wait != workflow.WaitAgent {
		t.Fatalf("task a = %+v, want its retro waiting for its agent; effects = %+v", waiting.Tasks[0], effects)
	}

	waiting.OpenChildren = []workflow.OpenChild{{Key: "LEG-9", Status: "todo"}}
	waiting.Tasks[1].State = workflow.TaskDone
	next, effects := workflow.Step(waiting, workflow.NewAgentAvailable(300, 3))

	var told, owed, saved bool
	for _, effect := range effects {
		if effect.Kind == workflow.EffectNotice && effect.Notice.Kind == workflow.NoticeAwaitingChildren && effect.Notice.To == state.Owner && effect.Notice.Task == "a" {
			told = true
		}
		if effect.Kind == workflow.EffectAwaitChildren && effect.Owe.Task == "a" && effect.Owe.Phase == workflow.Retro {
			saved = true
		}
		if effect.Kind == workflow.EffectOweTask && effect.Owe.Task == "a" && effect.Owe.Place == 4 {
			owed = true
		}
	}
	if owed || next.Tasks[0].State != workflow.TaskAwaitingChildren || next.ChildrenWait.Start != workflow.Retro || !told || !saved {
		t.Fatalf("with child LEG-9 open, task a = %+v, retro owed = %v, owner told = %v, retro saved = %v; want the retro held and saved and the owner told",
			next.Tasks[0], owed, told, saved)
	}
}
