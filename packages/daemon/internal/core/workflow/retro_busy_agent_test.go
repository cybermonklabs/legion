package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

const retroImplementer = "LEG-7/implementer"

// retroState is task a of LEG-7 at its testing step, its retro next; task m holds the implementer,
// a's retro agent, while busy, and is done otherwise.
func retroState(busy bool) workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Planning, Role: workflow.Planner, Claim: "LEG-7/planner"},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: retroImplementer, Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: "LEG-7/tester"},
		{Phase: workflow.Retro, Role: workflow.Implementer, Claim: retroImplementer},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: "LEG-7/merger"},
	}
	other := workflow.TaskDone
	if busy {
		other = workflow.TaskRunning
	}
	return workflow.State{
		Issue: "LEG-7", Tree: "LEG-1", Generation: 3, Owner: "LEG-1/architect",
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"}, MovedAt: 100,
		Tasks: []workflow.Task{
			{ID: "a", Line: line, At: 3, State: workflow.TaskRunning},
			{ID: "m", At: 1, State: other,
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: retroImplementer, Implements: true}}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: retroImplementer, Entry: 1, Given: true},
			{Task: "a", Place: 3, Role: workflow.Tester, Claim: "LEG-7/tester", Entry: 1, Given: true},
		},
		Rows: []workflow.Row{
			{Task: "a", Place: 1, Role: workflow.Planner, Claim: "LEG-7/planner", Commit: "h0", Record: "rec-plan", Version: 1, Report: `{"head":"h0"}`, Session: "s-planner", Completed: 50},
			{Task: "a", Place: 2, Role: workflow.Implementer, Claim: retroImplementer, Commit: "h2", Record: "rec-impl", Version: 1, Report: `{"head":"h2"}`, Session: "s-impl", Completed: 100},
		},
	}
}

func owesRetro(effects []workflow.Effect) bool {
	for _, effect := range effects {
		if effect.Kind == workflow.EffectOweTask && effect.Owe.Task == "a" && effect.Owe.Place == 4 {
			return true
		}
	}
	return false
}

// A retro place waits for its own agent while that agent is busy, as a step place does: the retro's
// agent is the implementer (R13), and an agent does one step at a time. It never waits for another
// agent of the issue. doc.go says so in its line rules and at its agent wait.
func TestARetroPlaceWaitsForItsOwnBusyAgent(t *testing.T) {
	t.Parallel()
	pass := workflow.Report{Key: "tester-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"h2","verdict":"pass"}`,
		Record: "rec-test", Version: 1, Session: "s-tester"}
	for _, tc := range []struct {
		name  string
		state workflow.State
		waits bool
	}{
		{"a retro given to its busy agent waits for it", retroState(true), true},
		{"a retro given to its idle agent goes at once", retroState(false), false},
		{"a retro whose agent is idle goes at once while another agent of the issue works", func() workflow.State {
			s := retroState(true)
			s.Tasks[1].Line = []workflow.LineStep{{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "LEG-7/reviewer"}}
			return s
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, effects := workflow.Step(tc.state, workflow.NewReport(200, pass))
			task := next.Tasks[0]
			awaits := false
			for _, effect := range effects {
				awaits = awaits || effect.Kind == workflow.EffectAwaitAgent
			}
			if task.At != 4 {
				t.Fatalf("task a stands at place %d, want its retro at 4; effects = %+v", task.At, effects)
			}
			if tc.waits {
				if task.Wait != workflow.WaitAgent || !awaits || owesRetro(effects) {
					t.Fatalf("task a = %+v, await_agent = %v, retro owed = %v; want the retro waiting for its busy agent and not owed; effects = %+v",
						task, awaits, owesRetro(effects), effects)
				}
				return
			}
			if task.Wait != "" || awaits || !owesRetro(effects) {
				t.Fatalf("task a = %+v, await_agent = %v, retro owed = %v; want the retro owed at once with no wait; effects = %+v",
					task, awaits, owesRetro(effects), effects)
			}
		})
	}
}
