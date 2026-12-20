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
	for _, c := range []struct {
		name, control string
		start         State
		// owes and waits are the owe_task (from an agent wait) and await_agent effects the hand-off
		// must emit; none of either means the state is unchanged and nothing is emitted.
		owes, waits int
	}{
		{"a free hand-off starts at once", "every handed start waits (the core before S2)", freeAtReview, 1, 0},
		{"an owed start is not checked again", "the hand-off withdraws the owed start and waits, or owes it a second time", owing, 0, 0},
		{"a hand-off whose own run is stored under a claim another task runs waits", "the busy read takes the line's claim, not the stored one", stored, 0, 1},
		{"the same hand-off with no stored run of its own starts at once", "the busy read finds the agent busy through the stored claim of another place", lineOnly, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			next, effects := Step(c.start, NewAwaitAgent(300, reviewerStart()))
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
			if c.owes+c.waits == 0 && (len(effects) != 0 || !reflect.DeepEqual(next, c.start)) {
				t.Fatalf("the hand-off changed the state or emitted %s, want nothing\nthis case catches: %s", encoded(effects), c.control)
			}
			if c.owes == 1 && (next.Tasks[0].Wait != "" || len(next.AgentWaiters) != 0) {
				t.Fatalf("a start owed at once left a wait: Wait %q, waiters %+v\nthis case catches: %s", next.Tasks[0].Wait, next.AgentWaiters, c.control)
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

// A member of a group waits for an agent its unreported sibling's open run holds, at the member's
// own place; the member's own run holds nothing back, another task's running step holds the agent,
// and a sibling whose report the group took holds it no more. The record's running agents list a
// member waiting for its agent as running, so the sibling's hold is read from its open run.
func TestAJoinedMemberWaitsForAnAgentOccupiedByItsSibling(t *testing.T) {
	t.Parallel()
	line := []LineStep{{Phase: Testing, Role: "tester", Claim: "tester-claim", Agent: "shared"},
		{Phase: Reviewing, Role: "reviewer", Claim: "reviewer-claim", Agent: "shared", Together: true}}
	task := Task{ID: "a", At: 1, State: TaskRunning, Line: line}
	busy := func(s State) bool {
		st := &stepping{s: s}
		return st.memberBusy(memberView(s.Tasks[0], 2), line[1], "reviewer-claim")
	}
	state := State{Generation: 1, Tasks: []Task{task}, RunningAgentsKnown: true,
		OpenRuns: []OpenRun{{Task: "a", Place: 1, Role: "tester", Claim: "tester-claim", Entry: 1, Generation: 1}}}
	if !busy(state) {
		t.Fatal("reviewer did not wait for the same task's running tester on their shared agent")
	}
	state.OpenRuns[0] = OpenRun{Task: "a", Place: 2, Role: "reviewer", Claim: "reviewer-claim", Entry: 1, Generation: 1}
	if busy(state) {
		t.Fatal("a member's own run made that same member busy")
	}
	state.OpenRuns = nil
	state.RunningAgents = []AgentOccupant{{Task: "a", Place: 1, Agent: "shared"}}
	if busy(state) {
		t.Fatal("the record's listing of an unreported sibling as running held the agent with no run of it open")
	}
	state.RunningAgents = []AgentOccupant{{Task: "b", Place: 1, Agent: "shared"}}
	if !busy(state) {
		t.Fatal("a different task's running step did not hold the shared agent")
	}
	state.RunningAgents = nil
	state.OpenRuns = []OpenRun{{Task: "a", Place: 1, Role: "tester", Claim: "tester-claim", Entry: 1, Generation: 1}}
	state.Tasks[0].GroupTaken = []TakenReport{{Place: 1}}
	if busy(state) {
		t.Fatal("a sibling whose report the group took still held the shared agent")
	}
}
