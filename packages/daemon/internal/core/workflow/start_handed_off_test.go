package workflow

import (
	"reflect"
	"testing"
)

// The core's answer to a start the engine hands it (one decider of "the agent is busy"): the Go
// twins of the copy's StartHandedOff cases. A busy hand-off waits, and the same busy hand-off twice
// opens one wait: awaitAgentSequences holds both.
func TestAStartHandedToTheCoreIsDecidedThere(t *testing.T) {
	t.Parallel()
	// freeAtReview is task a at its reviewing step with no wait, the task m that worked the agent
	// done: the agent is free.
	freeAtReview := with(busyReviewer(""), func(s *State) {
		s.Tasks[0].At = 4
		s.Tasks[1].State = TaskDone
	})
	// owing is the core's owe of a's reviewing start, its agent free.
	owing := reviewerResumed(freedReviewer())
	// stored is freeAtReview with the record's snapshot of the running steps: a's own open run at
	// its place is stored under the agent-named claim "legacy" while its line names the reviewer's
	// claim, and task m runs under "legacy".
	stored := with(freeAtReview, func(s *State) {
		s.RunningAgentsKnown = true
		s.RunningAgents = []AgentOccupant{{Task: "a", Place: 4, ClaimAgent: "legacy"}, {Task: "m", Place: 1, ClaimAgent: "legacy"}}
	})
	// lineOnly is stored without a's own run: the start runs under the line's claim, which nothing holds.
	lineOnly := with(stored, func(s *State) { s.RunningAgents = []AgentOccupant{{Task: "m", Place: 1, ClaimAgent: "legacy"}} })
	waiting := with(busyReviewer(""), func(s *State) {
		s.Tasks[0].At = 4
		s.Tasks[0].Wait = WaitAgent
	})
	freeWithWait := with(waiting, func(s *State) { s.Tasks[1].State = TaskDone })
	owedWithWait := with(owing, func(s *State) { s.Tasks[0].Wait = WaitAgent })
	for _, c := range []struct {
		name, control string
		start         State
		owes, waits   int
		wantWait      string
	}{
		{"a free hand-off starts at once", "every handed start waits", freeAtReview, 1, 0, ""},
		{"an owed start is not checked again", "the hand-off withdraws the owed start or owes it again", owing, 0, 0, ""},
		{"a free hand-off clears the wait when it owes the start", "the free branch leaves the task waiting", freeWithWait, 1, 0, ""},
		{"a free hand-off clears the wait when the start is already owed", "the early return leaves the task waiting", owedWithWait, 0, 0, ""},
		{"a busy hand-off keeps the wait", "the hand-off clears the wait even while the agent is busy", waiting, 0, 1, WaitAgent},
		{"a hand-off whose own run is stored under a claim another task runs waits", "the busy read takes the line's claim, not the stored one", stored, 0, 1, WaitAgent},
		{"the same hand-off with no stored run of its own starts at once", "the busy read finds the agent busy through the stored claim of another place", lineOnly, 1, 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			given := clone(c.start)
			next, effects := Step(c.start, NewAwaitAgent(300, reviewerStart()))
			if !reflect.DeepEqual(c.start, given) {
				t.Fatal("the hand-off changed the state it was given")
			}
			if got := next.Tasks[0].Wait; got != c.wantWait {
				t.Errorf("the hand-off left the task's wait %q, want %q\nthis case catches: %s", got, c.wantWait, c.control)
			}
			var owes, waits int
			for _, f := range effects {
				switch {
				case f.Kind == EffectOweTask && f.Owe.FromAgentWait && f.Owe.Task == "a" && f.Owe.Place == 4:
					owes++
				case f.Kind == EffectAwaitAgent:
					waits++
				}
			}
			if owes != c.owes || waits != c.waits {
				t.Fatalf("the hand-off emitted %d starts and %d waits, want %d and %d: %s\nthis case catches: %s", owes, waits, c.owes, c.waits, encoded(effects), c.control)
			}
			if c.owes+c.waits == 0 {
				given.Tasks[0].Wait = c.wantWait
				if len(effects) != 0 || !reflect.DeepEqual(next, given) {
					t.Fatalf("the hand-off changed more than the task's wait or emitted %s, want nothing else\nthis case catches: %s", encoded(effects), c.control)
				}
			}
			if c.owes == 1 && len(next.AgentWaiters) != 0 {
				t.Fatalf("a start owed at once left waiters %+v\nthis case catches: %s", next.AgentWaiters, c.control)
			}
		})
	}
}

// A wait opened against a stored claim is released when that claim's run ends, and not while it
// runs: the hand-on reads the agent the waiting start runs as now (startIdentity), not the line's
// names the wait recorded. The Go twin of the copy's C5Starts.held_starts_kept_coverage.
func TestAWaitHeldByAStoredClaimStartsOnlyOnceThatClaimIsFree(t *testing.T) {
	t.Parallel()
	waiting := with(busyReviewer(""), func(s *State) {
		s.Tasks[0].At = 4
		s.Tasks[0].Wait = WaitAgent
		s.Tasks[1].State = TaskDone
		s.AgentWaiters = []AgentWaiter{reviewerWaiter(200, 1)}
		s.LastEffect = 2
		s.RunningAgentsKnown = true
		s.RunningAgents = []AgentOccupant{{Task: "a", Place: 4, ClaimAgent: "legacy"}, {Task: "m", Place: 1, ClaimAgent: "legacy"}}
	})
	if next, effects := Step(waiting, NewAgentAvailable(300, 3)); len(effects) != 0 || !reflect.DeepEqual(next, waiting) {
		t.Fatalf("while another task runs the stored claim, an agent_available emitted %s; want the wait held\nthis case catches: the hand-on reads the line's claim the wait recorded", encoded(effects))
	}
	freed := with(waiting, func(s *State) { s.RunningAgents = []AgentOccupant{{Task: "a", Place: 4, ClaimAgent: "legacy"}} })
	_, effects := Step(freed, NewAgentAvailable(400, 3))
	started := 0
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.FromAgentWait && f.Owe.Task == "a" {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("once the stored claim's other run ended, the agent_available emitted %s; want one start of a\nthis case catches: the wait is lost or started twice", encoded(effects))
	}
}
