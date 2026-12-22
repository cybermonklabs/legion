package workflow

import (
	"slices"
	"testing"
	"time"
)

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

// agentAvailable visits, in a pass, as many waiters as the list held when the pass began, as the
// copy's agentAvailable does (the copy's CHECK). A pass that re-read the live list would find a
// waiter an entry parked again during the pass ready again and never end. No entry parks a waiter
// again today, so this test fails on a loop that re-reads the list only with an await_agent planted
// in enterReady (its control); it bounds the pass by time so the failure is a failure and not a
// hang.
func TestAgentAvailableVisitsEachWaiterOncePerPass(t *testing.T) {
	t.Parallel()
	waiting, _ := Step(busyRunAgain(), busyRunAgainFails())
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

// ownClaim is the issue's own architect: the claim a step of the key owner runs on
// (record.StepRunClaim), which names no agent of the issue (record.PlaceAgent).
const ownClaim = "LEG-7/architect"

// The steps `tester:owner`, `acceptance:owner` and `tester:k` as the loader reads them (lineSteps):
// the role of a step of the key owner is its architect (record.PlaceRole), and it names no agent.
var (
	ownersTest       = LineStep{Phase: Testing, Role: Architect, Claim: ownClaim, Type: TypeTesting, Owner: true, Key: "owner"}
	ownersAcceptance = LineStep{Phase: Accepting, Role: Architect, Claim: ownClaim, Type: "acceptance", Owner: true, Key: "owner"}
	keyedTest        = LineStep{Phase: Testing, Role: Tester, Claim: "LEG-7/k", Type: TypeTesting, Agent: "k", ClaimAgent: "k", Key: "k"}
)

// ownerBusy is task b of LEG-7 at its outliner, whose next step is next, while task a works its one
// step, running, entered with no wait. occupant is a's step in the record's snapshot of running
// agents, as the loader gives it; with none the core derives what runs from the tasks.
func ownerBusy(running, next LineStep, occupant AgentOccupant) State {
	outline := LineStep{Phase: StepPhase, Role: "outliner", Claim: cOutliner, Type: TypePlanning, Agent: "outliner", ClaimAgent: "outliner"}
	run := Run{Task: "a", Place: 1, Role: running.Role, Claim: running.Claim, Entry: 1, Given: true}
	if running.Phase == Accepting {
		run.Entry, run.Given = 0, false
	}
	s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, OwnArchitect: ownClaim,
		Tasks: []Task{{ID: "a", Line: []LineStep{running}, At: 1, State: TaskRunning},
			{ID: "b", Line: []LineStep{outline, next}, At: 1, State: TaskRunning}},
		Runs: []Run{run, {Task: "b", Place: 1, Role: "outliner", Claim: cOutliner, Entry: 1, Given: true}}}
	if occupant != (AgentOccupant{}) {
		s.RunningAgentsKnown, s.RunningAgents = true, []AgentOccupant{occupant}
	}
	return s
}

// outlined is the outliner's pass of b's first step at 200, which moves b into its next step.
func outlined() Event {
	return NewReport(200, Report{Key: "outlined", Claim: cOutliner, Role: "outliner", Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictPass, Summary: "outlined"})
}

// startOfB is the effect of kind that holds or owes the start of b's step at place 2, nil for none.
func startOfB(effects []Effect, kind EffectKind) *Effect {
	i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == kind && f.Owe.Task == "b" && f.Owe.Place == 2 })
	if i < 0 {
		return nil
	}
	return &effects[i]
}

// The owner is one agent (spec R6): a step of the key owner waits while the owner works a step of
// another task, its acceptance included, and starts at the agent_available after that step ends.
// Its claim is its agent, so it holds no other agent, and a keyed agent waits as before. The control
// is the owner exemption this replaced (agentBusyUnder, agentRunning and rememberRunningAgent read
// a step of the key owner as no agent's): each case that waits, and the owner's start that goes at
// once, which keeps its agent in the snapshot the step leaves, fail under it; the cases of another
// agent pass under both.
func TestAStepOfTheKeyOwnerWaitsForTheOwner(t *testing.T) {
	t.Parallel()
	owners := AgentOccupant{Task: "a", Place: 1, ClaimAgent: ownClaim}
	keyed := AgentOccupant{Task: "a", Place: 1, Agent: "k", ClaimAgent: "k"}
	for _, tc := range []struct {
		name          string
		running, next LineStep
		occupant      AgentOccupant
		waits         bool
		holds         AgentOccupant
	}{
		{name: "an owner's step waits while the owner works another task's step", running: ownersTest, next: ownersTest, occupant: owners, waits: true},
		{name: "an owner's step waits while the owner accepts another task", running: ownersAcceptance, next: ownersTest, occupant: owners, waits: true},
		{name: "an owner's step waits for the owner's step the tasks name", running: ownersTest, next: ownersTest, waits: true},
		{name: "an owner's step goes at once while another agent works", running: keyedTest, next: ownersTest, occupant: keyed,
			holds: AgentOccupant{Task: "b", Place: 2, ClaimAgent: ownClaim}},
		{name: "a keyed step waits while its agent works another task", running: keyedTest, next: keyedTest, occupant: keyed, waits: true},
		{name: "a keyed step goes at once while the owner works", running: ownersTest, next: keyedTest, occupant: owners,
			holds: AgentOccupant{Task: "b", Place: 2, Agent: "k", ClaimAgent: "k"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			moved, effects := Step(ownerBusy(tc.running, tc.next, tc.occupant), outlined())
			b := moved.Tasks[1]
			if b.At != 2 {
				t.Fatalf("task b stands at %d, want its next step at 2: this case proves nothing; effects = %+v", b.At, effects)
			}
			awaits, owes := startOfB(effects, EffectAwaitAgent), startOfB(effects, EffectOweTask)
			if !tc.waits {
				if b.Wait != "" || awaits != nil || owes == nil || owes.Owe.Claim != tc.next.Claim {
					t.Fatalf("task b waits %q, await_agent %+v, owe_task %+v; want its start owed at once on %s", b.Wait, awaits, owes, tc.next.Claim)
				}
				if !slices.Contains(moved.RunningAgents, tc.holds) {
					t.Fatalf("running agents = %+v, want b's start holding %+v", moved.RunningAgents, tc.holds)
				}
				return
			}
			if b.Wait != WaitAgent || awaits == nil || awaits.Owe.Claim != tc.next.Claim || owes != nil {
				t.Fatalf("task b waits %q, await_agent %+v, owe_task %+v; want its start held for its busy agent", b.Wait, awaits, owes)
			}
			if still, effects := Step(moved, NewAgentAvailable(300, 3)); still.Tasks[1].Wait != WaitAgent || startOfB(effects, EffectOweTask) != nil {
				t.Fatalf("agent_available while a works left b waiting %q with %+v; want b still held", still.Tasks[1].Wait, effects)
			}
			free := with(moved, func(s *State) {
				s.Tasks[0].State = TaskPassed
				s.RunningAgents = nil
			})
			started, effects := Step(free, NewAgentAvailable(300, 3))
			owed := startOfB(effects, EffectOweTask)
			if started.Tasks[1].Wait != "" || owed == nil || !owed.Owe.FromAgentWait || owed.Owe.Claim != tc.next.Claim {
				t.Fatalf("agent_available after a ended left b waiting %q, owe_task %+v; want b's held start owed on %s", started.Tasks[1].Wait, owed, tc.next.Claim)
			}
		})
	}
}

// The owner's acceptance owes no task and raises no entry, but it is a step the owner works, so its
// entry keeps the owner's claim in the snapshot the step leaves, as the record's next read gives it.
// The control is the acceptance's entry before this, which kept no occupant.
func TestTheOwnersAcceptanceHoldsTheOwnersClaim(t *testing.T) {
	t.Parallel()
	moved, effects := Step(ownerBusy(keyedTest, ownersAcceptance, AgentOccupant{Task: "a", Place: 1, Agent: "k", ClaimAgent: "k"}), outlined())
	b := moved.Tasks[1]
	if b.At != 2 || b.Wait != "" || startOfB(effects, EffectAwaitAgent) != nil || startOfB(effects, EffectOweTask) != nil {
		t.Fatalf("task b = %+v with %+v; want it entered at its acceptance, owed nothing: this case proves nothing", b, effects)
	}
	if want := (AgentOccupant{Task: "b", Place: 2, ClaimAgent: ownClaim}); !slices.Contains(moved.RunningAgents, want) {
		t.Fatalf("running agents = %+v, want the acceptance holding %+v", moved.RunningAgents, want)
	}
}

// A parent held for its children before the owner's retro holds no claim: its hold keeps none
// (rememberHeldRetroAgent), and the owner works no step of it until the hold ends, so another task's
// step of the key owner goes at once. The open child keeps the parent held through the report's
// settle. The control is the derived read without its skip of such a parent, which reads the held
// retro as the owner's running step and holds b's start.
func TestAParentHeldBeforeTheOwnersRetroHoldsNoClaim(t *testing.T) {
	t.Parallel()
	held := with(ownerBusy(ownersAcceptance, ownersTest, AgentOccupant{}), func(s *State) {
		s.Tasks[0].Line = append(s.Tasks[0].Line, LineStep{Phase: Retro, Role: Implementer, Claim: cImplementer})
		s.Tasks[0].At, s.Tasks[0].State, s.Tasks[0].OwnersRetro = 2, TaskHeldForChildren, true
		s.OpenChildren = []OpenChild{{Key: "LEG-8", Status: "todo"}}
	})
	moved, effects := Step(held, outlined())
	if a := moved.Tasks[0]; a.State != TaskHeldForChildren || a.At != 2 {
		t.Fatalf("task a = %+v; want it held for its children at its retro: this case proves nothing", a)
	}
	if b := moved.Tasks[1]; b.At != 2 || b.Wait != "" || startOfB(effects, EffectOweTask) == nil {
		t.Fatalf("task b = %+v with %+v; want its owner's step owed at once", b, effects)
	}
}
