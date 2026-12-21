package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// awaitAgent is the await_agent the workflow core emits for wait (agent_wait.go): it holds the
// start from the project's time, here the rig's clock, which the engine's start keeps the step's
// wait from.
func awaitAgent(r *rig, wait workflow.Owe) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectAwaitAgent, Owe: wait,
		AgentWait: workflow.AgentWaitIdentity{Since: core.Time(r.clock.Now().UnixMilli())}}
}

// An await_agent is the workflow core's wait for the step's agent: its carrier starts nothing and
// keeps the start whole on the task's row (the engine's awaitAgent), and the fact's settle hands
// the agent on (agent_available). Here the record holds no other task, so the agent is free: the
// core owes the start from its wait (an owe_task, kept until it is delivered), which the engine
// starts once, naming that owe_task, at the place the agent was awaited at.
//
// The fault it catches is a second owner of the wait: an engine that starts the awaited step
// itself, owing nothing, beside the core's start from its wait (two starts), or a wait nobody
// hands on (no start).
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
