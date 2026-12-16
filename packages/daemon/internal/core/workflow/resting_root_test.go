package workflow_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A resting root the record names with no steps still holds the retro: the hold's words name the
// root without its steps, and the step does not panic.
func TestARestingRootWithNoStepsHoldsTheRetro(t *testing.T) {
	s := workflow.State{
		Issue:      "LEG-1",
		Generation: 1,
		Owner:      "arch",
		Tasks: []workflow.Task{{
			Line: []workflow.LineStep{
				{Phase: workflow.Planning, Role: workflow.Planner, Claim: "plan-1"},
				{Phase: workflow.Retro, Role: "retro", Claim: "retro-1"},
			},
			At:    1,
			State: workflow.TaskRunning,
		}},
		Resting: []workflow.RestingRoot{{Key: "LEG-20", Phase: workflow.Implementing}},
	}
	report := workflow.Report{Key: "k1", Claim: "plan-1", Role: workflow.Planner, Generation: 1, Serving: 1,
		Body: `{"plan":"p"}`, Write: workflow.WriteWritten}

	var next workflow.State
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("Step panicked moving the task into its retro under a resting root with no steps: %v", p)
			}
		}()
		next, _ = workflow.Step(s, workflow.NewReport(10, report))
	}()
	if got := next.Tasks[0].State; got != workflow.TaskHeldForChildren {
		t.Fatalf("the task is %q after the move into its retro, want %q", got, workflow.TaskHeldForChildren)
	}
}
