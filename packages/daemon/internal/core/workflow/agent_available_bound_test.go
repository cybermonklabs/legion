package workflow

import (
	"testing"
	"time"
)

// agentAvailable visits, in a pass, as many waiters as the list held when the pass began, as the
// copy's agentAvailable does (the copy's CHECK of 2026-12-16). A pass that re-read the live list
// would find a waiter an entry parked again during the pass ready again and never end: CHECK planted
// an await_agent in enterReady and the comparison filled 76 GiB. No entry parks a waiter again
// today, so this test fails on the old loop only with that plant (its control); it bounds the pass
// by time so the failure is a failure and not a hang.
func TestAgentAvailableVisitsEachWaiterOncePerPass(t *testing.T) {
	t.Parallel()
	waiting, _ := Step(rerunBusy(), rerunFails())
	if len(waiting.AgentWaiters) != 1 {
		t.Fatalf("agent waiters = %+v: want a's one wait", waiting.AgentWaiters)
	}
	free := with(waiting, func(s *State) { s.RunningAgents = nil })
	type answer struct {
		next    State
		effects []Effect
	}
	done := make(chan answer, 1)
	go func() {
		next, effects := Step(free, NewAgentAvailable(201, 3))
		done <- answer{next, effects}
	}()
	select {
	case got := <-done:
		closes := 0
		for _, e := range got.effects {
			if e.Kind == EffectClose && e.Close.Kind == "start" {
				closes++
			}
		}
		if closes != 1 {
			t.Fatalf("agent_available closed %d waits, want a's one: each waiter is visited once in a pass", closes)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent_available did not end in 5s: a pass visits a waiter an entry parked again")
	}
}
