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

func TestTakingAMergeAlreadyMadeDropsItsOccupant(t *testing.T) {
	t.Parallel()
	merger := AgentOccupant{Task: "a", Place: 1, Agent: Merger, ClaimAgent: Merger}
	other := AgentOccupant{Task: "b", Place: 1, Agent: Tester, ClaimAgent: Tester}
	start := Owe{Task: "a", Place: 1, Role: Merger, Phase: Merging, Claim: cMerger}
	for _, tc := range []struct {
		name      string
		pullState string
		wantState TaskState
		wantRows  []AgentOccupant
		wantKinds []EffectKind
	}{
		{"already merged", PullRequestMerged, TaskVerifying, []AgentOccupant{other}, []EffectKind{EffectTakeMerge}},
		{"still open", PullRequestOpen, TaskRunning, []AgentOccupant{merger, other}, []EffectKind{EffectOweTask, EffectOpen}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{
				Issue: "L-7", Generation: 3, RunningAgentsKnown: true, RunningAgents: []AgentOccupant{merger, other},
				Tasks: []Task{
					{ID: "a", At: 1, State: TaskRunning, PullState: tc.pullState,
						Line: []LineStep{{Phase: Merging, Role: Merger, Claim: cMerger}}},
					{ID: "b", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}}},
				},
			}
			next, effects := Step(s, NewAwaitAgent(300, start))
			var kinds []EffectKind
			for _, e := range effects {
				kinds = append(kinds, e.Kind)
			}
			if !reflect.DeepEqual(kinds, tc.wantKinds) || next.Tasks[0].State != tc.wantState {
				t.Fatalf("hand-off emitted %v and left task a %q, want %v and %q", kinds, next.Tasks[0].State, tc.wantKinds, tc.wantState)
			}
			if !reflect.DeepEqual(next.RunningAgents, tc.wantRows) {
				t.Errorf("running agents = %+v, want %+v", next.RunningAgents, tc.wantRows)
			}
		})
	}
}

// A hand-off of the start of a group's first member reads that member's agent as the start runs
// under it (startIdentity), as a hand-off of a step of no group does: the member's own run stored
// under an agent-named claim another task runs makes the member wait, and the group's other
// member, whose agent is free, starts. Without the stored run, the first member starts.
func TestAGroupHandOffReadsItsFirstMembersStoredClaim(t *testing.T) {
	t.Parallel()
	// joined is atTesting with the reviewer joined to the tester, so task a stands at its group
	// [3, 4]: its own run at 3 is stored under the agent-named claim "legacy", and task m runs
	// under "legacy".
	joined := with(atTesting(), func(s *State) {
		s.Tasks[0].Line[3].Together = true
		s.Tasks = append(s.Tasks, Task{ID: "m", At: 1, State: TaskRunning, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "legacy"}}})
		s.RunningAgentsKnown = true
		s.RunningAgents = []AgentOccupant{{Task: "a", Place: 3, ClaimAgent: "legacy"}, {Task: "m", Place: 1, ClaimAgent: "legacy"}}
	})
	lineOnly := with(joined, func(s *State) { s.RunningAgents = []AgentOccupant{{Task: "m", Place: 1, ClaimAgent: "legacy"}} })
	start := Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing}
	for _, c := range []struct {
		name, control string
		start         State
		// owes and waits are the members (by place) the hand-off owes a start and holds a start
		// in the agent queue.
		owes, waits []int64
	}{
		{"the first member's run stored under a claim another task runs waits", "a member's busy read takes the line's claim, not the stored one", joined, []int64{4}, []int64{3}},
		{"with no stored run of its own the first member starts", "the busy read finds the agent busy through another task's stored claim", lineOnly, []int64{3, 4}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(c.start, NewAwaitAgent(300, start))
			var owes, waits []int64
			for _, f := range effects {
				switch {
				case f.Kind == EffectOweTask && f.Owe.Task == "a":
					owes = append(owes, f.Owe.Place)
				case f.Kind == EffectAwaitAgent && f.Owe.Task == "a":
					waits = append(waits, f.Owe.Place)
				}
			}
			if !reflect.DeepEqual(owes, c.owes) || !reflect.DeepEqual(waits, c.waits) {
				t.Fatalf("the hand-off owed members %v and held %v, want %v and %v: %s\nthis case catches: %s", owes, waits, c.owes, c.waits, encoded(effects), c.control)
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

// A standing later member alone cannot block the lead before the handoff starts either member.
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
	if !busy(state) {
		t.Fatal("the standing tester did not hold the agent for the next member")
	}
	state.RunningAgents[0].ChildrenHeld = true
	if busy(state) {
		t.Fatal("a tester held by its children held the agent")
	}
	state.RunningAgents = []AgentOccupant{{Task: "a", Place: 2, Agent: "shared"}}
	if (&stepping{s: state}).memberBusy(task, line[0], "tester-claim") {
		t.Fatal("a later member that has not started held the agent of the lead")
	}
	state.RunningAgents = []AgentOccupant{{Task: "b", Place: 1, Agent: "shared"}}
	if !busy(state) {
		t.Fatal("a different task's running step did not hold the shared agent")
	}
	state.RunningAgents = nil
	state.OpenRuns = []OpenRun{{Task: "a", Place: 1, Role: "tester", Claim: "tester-claim", Entry: 1, Generation: 1}}
	state.Tasks[0].GroupTaken = []int64{1}
	if busy(state) {
		t.Fatal("a sibling whose report the group took still held the shared agent")
	}
}
