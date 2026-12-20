//go:build leancopy

package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

func attesterCycle(shared bool) workflow.State {
	inputAgent := "other"
	if shared {
		inputAgent = "k"
	}
	return workflow.State{
		Issue: "L-7", Generation: 3, Attests: true, RunningAgentsKnown: true,
		Tasks: []workflow.Task{
			{ID: "u", State: workflow.TaskRunning, At: 1, Wait: workflow.WaitAgent, PassedHead: "u0",
				Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "cu", Agent: inputAgent, Implements: true}}},
			{ID: "w", State: workflow.TaskRunning, At: 1, Needs: []string{"u"}, JoinAttempt: 1,
				JoinedHead: "w0", JoinedInputs: []workflow.Input{{Key: "u", Head: "u0"}},
				Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "cw", Agent: "k", Attests: true}}},
		},
		RunningAgents: []workflow.AgentOccupant{{Task: "w", Place: 1, Agent: "k", ClaimAgent: "cw"}},
		OpenRuns:      []workflow.OpenRun{{Generation: 3, Task: "w", Place: 1, Role: workflow.Tester, Claim: "cw", Entry: 2}},
	}
}

func TestStepAgreesWithLean_AttesterAgentCycle(t *testing.T) {
	requireLean(t)
	for _, shared := range []bool{true, false} {
		name := "separate"
		if shared {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			s := attesterCycle(shared)
			e := workflow.NewSettle(200)
			got, effects := workflow.Step(s, e)
			joined := slices.ContainsFunc(effects, func(f workflow.Effect) bool { return f.Kind == workflow.EffectJoin && f.Join.Task == "w" })
			ended := slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectEndStep && f.Step.Task == "w" && f.Step.Result == workflow.ResultStopped
			})
			if joined != shared || ended != shared {
				t.Fatalf("shared=%t: task=%+v effects=%+v", shared, got.Tasks[1], effects)
			}
			if d, err := compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{e}, nil); err != nil || d != nil {
				t.Fatalf("Go and Lean disagree: %v %v", d, err)
			}
			// Plant the old settle: suppress only the agent-wait trigger, then restore it in the result.
			old := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
				s.Tasks = slices.Clone(s.Tasks)
				s.Tasks[0].Wait = ""
				next, effects := workflow.Step(s, e)
				next.Tasks[0].Wait = workflow.WaitAgent
				return next, effects
			}
			d, err := compareWithLean(leancopy.Copy, old, s, []workflow.Event{e}, nil)
			if err != nil || (d != nil) != shared {
				t.Fatalf("old settle comparison shared=%t: difference=%v error=%v", shared, d, err)
			}
		})
	}
}
