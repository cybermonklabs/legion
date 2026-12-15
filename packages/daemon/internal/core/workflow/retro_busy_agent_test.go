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
	pass := workflow.Report{Key: "tester-pass", Claim: "LEG-7/tester", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: workflow.VerdictPass, Summary: "tests pass", Body: `{"head":"h2","verdict":"pass"}`, Write: workflow.WriteWritten,
		Record: "rec-test", Version: 1, Session: "s-tester"}
	for _, tc := range []struct {
		name  string
		state workflow.State
		waits bool
	}{
		{"a retro given to its busy agent waits for it", toldRecordState(true), true},
		{"a retro given to its idle agent goes at once", toldRecordState(false), false},
		{"a retro whose agent is idle goes at once while another agent of the issue works", func() workflow.State {
			s := toldRecordState(true)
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
