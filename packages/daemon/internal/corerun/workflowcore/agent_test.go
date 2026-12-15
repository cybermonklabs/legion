package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// An await_agent is carried through the engine's own start, which decides by the record whether the
// step's agent is busy (waitForAgent: it keeps the start whole on the task's row while busy, and
// starts it once free): the core owes no task and raises no entry, so the apply holds the engine to
// no entry, keeps nothing, and any start the engine queues names no owed effect. Here the record
// holds no other task, so the engine finds the agent free and starts the step.
func TestAnAwaitAgentIsTheEnginesStartOwingNothing(t *testing.T) {
	t.Parallel()
	r, planned := plannedRig(t)
	implementer := r.load(workflow.NewRestart(0)).Tasks[0].Line[1].Claim
	wait := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Report: planned,
		Reason: "its agent works task b"}
	r.carry("busy", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].Wait = 2, workflow.WaitAgent },
		workflow.Effect{Kind: workflow.EffectAwaitAgent, Owe: wait}, waitOpens(wait),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}})
	if kept := r.keptIDs(); len(kept) != 0 {
		t.Errorf("kept effects = %v, want none: the wait for an agent owes no task", kept)
	}
	for _, start := range r.starts() {
		if start.OwedEffect != 0 {
			t.Errorf("the outbox holds the start %+v naming owed effect %d, want none", start, start.OwedEffect)
		}
	}
	if task := r.load(workflow.NewRestart(0)).Tasks[0]; task.At != 2 {
		t.Errorf("the task stands at place %d, want the step its agent was awaited at, place 2", task.At)
	}
}
