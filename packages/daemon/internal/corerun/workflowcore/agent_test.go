package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func awaitAgent(r *rig, wait workflow.Owe) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectAwaitAgent, Owe: wait,
		AgentWait: workflow.AgentWaitIdentity{Since: core.Time(r.clock.Now().UnixMilli())}}
}

func TestAnAwaitAgentStartsOnceFromTheCoresWait(t *testing.T) {
	t.Parallel()
	r, planned := plannedRig(t)
	implementer := r.load(workflow.Event{}).Tasks[0].Line[1].Claim
	wait := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Report: planned,
		Reason: "its agent works task b"}
	r.carry("busy", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].Wait = 2, workflow.WaitAgent },
		awaitAgent(r, wait), waitOpens(wait),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}})
	kept := r.keptIDs()
	if len(kept) != 1 {
		t.Fatalf("kept effects = %v, want the one owe_task the core's wait owes once the agent is free", kept)
	}
	var starts int
	for _, start := range r.starts() {
		if start.Op != "start" {
			continue
		}
		starts++
		if start.OwedEffect != int64(kept[0]) {
			t.Errorf("the outbox holds the start %+v naming owed effect %d, want %d, the core's owe_task", start, start.OwedEffect, kept[0])
		}
	}
	if starts != 1 {
		t.Errorf("the outbox holds %d starts, want one", starts)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != 2 || task.Wait != "" {
		t.Errorf("the task stands at place %d waiting for %q, want the step its agent was awaited at, place 2, started", task.At, task.Wait)
	}
}
