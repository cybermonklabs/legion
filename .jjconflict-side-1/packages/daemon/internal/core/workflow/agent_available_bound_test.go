package workflow

import "testing"

// busyRunAgain is task a of LEG-7 at place 1, its outliner, the step its agent worker works, with
// the outliner's run of entry 1 there, while task b holds that agent: a fail of a's step runs it
// again (no implementation step stands before it), and its start waits for the agent.
func busyRunAgain() State {
	work := LineStep{Phase: StepPhase, Role: "outliner", Claim: cOutliner, Type: TypePlanning, Agent: "worker"}
	implement := LineStep{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation}
	return State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: "LEG-7/architect",
		Tasks: []Task{{ID: "a", Line: []LineStep{work, implement}, At: 1, State: TaskRunning},
			{ID: "b", Line: []LineStep{work}, At: 1, State: TaskRunning}},
		Runs:               []Run{{Task: "a", Place: 1, Role: "outliner", Claim: cOutliner, Entry: 1, Given: true}},
		RunningAgentsKnown: true,
		RunningAgents:      []AgentOccupant{{Task: "b", Agent: "worker", ClaimAgent: cOutliner}}}
}

// busyRunAgainFails is the outliner's fail of a's step at 200.
func busyRunAgainFails() Event {
	return NewReport(200, Report{Key: "fail", Claim: cOutliner, Role: "outliner", Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictFail, Summary: "retry"})
}

func TestAgentAvailableVisitsEachWaiterOncePerPass(t *testing.T) {
	t.Parallel()
	waiting, _ := Step(busyRunAgain(), busyRunAgainFails())
	if len(waiting.AgentWaiters) != 1 {
		t.Fatalf("agent waiters = %+v: want a's one wait", waiting.AgentWaiters)
	}
	free := with(waiting, func(s *State) { s.RunningAgents = nil })
	_, effects := Step(free, NewAgentAvailable(201, 3))
	closes := 0
	for _, e := range effects {
		if e.Kind == EffectClose && e.Close.Kind == "start" {
			closes++
		}
	}
	if closes != 1 {
		t.Fatalf("agent_available closed %d waits, want a's one: each waiter is visited once in a pass", closes)
	}
}
