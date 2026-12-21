package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A retro place waits for its own agent while that agent is busy, as a step place does: the retro's
// agent is the implementer (R13), and an agent does one step at a time. It never waits for another
// agent of the issue. doc.go says so in its line rules and at its agent wait.
func TestARetroPlaceWaitsForItsOwnBusyAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		occupiedRole string
		waits        bool
	}{
		{"a retro given to its busy agent waits for it", workflow.Implementer, true},
		{"a retro given to its idle agent goes at once", "", false},
		{"a retro whose agent is idle goes at once while another agent of the issue works", workflow.Reviewer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, pass := retroAgentFixture()
			switch tc.occupiedRole {
			case "":
				state.Tasks[1].State = workflow.TaskDone
			case workflow.Reviewer:
				state.Tasks[1].Line[0] = workflow.LineStep{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: "LEG-7/reviewer"}
			}
			next, effects := workflow.Step(state, workflow.NewReport(200, pass))
			task := next.Tasks[0]
			var awaits, owed bool
			for _, effect := range effects {
				if effect.Owe.Task == "a" && effect.Owe.Place == 4 {
					awaits = awaits || effect.Kind == workflow.EffectAwaitAgent
					owed = owed || effect.Kind == workflow.EffectOweTask
				}
			}
			if task.At != 4 {
				t.Fatalf("task a stands at place %d, want its retro at 4; effects = %+v", task.At, effects)
			}
			if tc.waits {
				if task.Wait != workflow.WaitAgent || !awaits || owed {
					t.Fatalf("task a = %+v, await_agent = %v, retro owed = %v; want the retro waiting for its busy agent and not owed; effects = %+v",
						task, awaits, owed, effects)
				}
				return
			}
			if task.Wait != "" || awaits || !owed {
				t.Fatalf("task a = %+v, await_agent = %v, retro owed = %v; want the retro owed at once with no wait; effects = %+v",
					task, awaits, owed, effects)
			}
		})
	}
}
