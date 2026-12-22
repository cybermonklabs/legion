package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The agent/input cycle: task u went back to its implementation step and its start
// waits for agent k (a wait the core owns, episode 7); task w tests u on agent k and holds k in an
// open run of generation 3, so w cannot report while u runs and u cannot start while w runs.
func attesterAgentCycle() State {
	return State{
		Issue: "L-7", Generation: 3, Owner: "L-1/architect", Attests: true, RunningAgentsKnown: true, LastEffect: 9,
		Tasks: []Task{
			{ID: "u", State: TaskRunning, At: 1, Wait: WaitAgent, Pass: 1, PassedHead: "u0",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "cu", Agent: "k", Implements: true}}},
			{ID: "w", State: TaskRunning, At: 1, Needs: []string{"u"}, JoinAttempt: 1,
				JoinedHead: "w0", JoinedInputs: []Input{{Key: "u", Head: "u0"}},
				Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "cw", Agent: "k", Attests: true}}},
		},
		AgentWaiters:  []AgentWaiter{uWaiter(7)},
		RunningAgents: []AgentOccupant{{Task: "w", Place: 1, Agent: "k", ClaimAgent: "cw"}},
		OpenRuns:      []OpenRun{{Generation: 3, Task: "w", Place: 1, Role: Tester, Claim: "cw", Entry: 2}},
		Owed:          []Owed{{Effect: 5, Claim: "cw", Task: "w", Place: 1, Role: Tester, Entry: 2}},
	}
}

// uWaiter is u's start waiting for agent k, as the core's waitAgent holds it.
func uWaiter(episode core.EffectID) AgentWaiter {
	return AgentWaiter{Generation: 3, Task: "u", Place: 1, Role: Implementer, Claim: "cu", Agent: "k", ClaimAgent: "cu",
		Since: 100, Episode: episode,
		Start: Owe{Claim: "cu", Role: Implementer, Task: "u", Place: 1, Phase: Implementing}}
}

// countOf is how many effects match.
func countOf(effects []Effect, match func(Effect) bool) int {
	n := 0
	for _, e := range effects {
		if match(e) {
			n++
		}
	}
	return n
}

func joinOf(task string) func(Effect) bool {
	return func(e Effect) bool { return e.Kind == EffectJoin && e.Join.Task == task }
}

// endOf matches the stopped end of task's run of generation 3, the issue's.
func endOf(task string) func(Effect) bool {
	return func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Task == task && e.Step.Result == ResultStopped && e.Step.Generation == 3
	}
}

func oweOf(task string) func(Effect) bool {
	return func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Task == task }
}

// reloaded is s as the next event's load reads it: the record's running steps (RunningAgents) are
// read again for every event (corerun/workflowcore/load.go, store.RunningSteps), and hold only a
// task that stands in its step (stepStanding).
func reloaded(s State) State {
	var running []AgentOccupant
	for _, o := range s.RunningAgents {
		if i, ok := taskIndex(s.Tasks, o.Task); ok {
			if _, stands := stepStanding(s.Tasks[i]); stands {
				running = append(running, o)
			}
		}
	}
	s.RunningAgents = running
	return s
}

// The settle ends the open run of the attester that holds the agent its returned input waits for,
// and only that run: an attester on another agent, an attester of another input, an attester with
// no open run, and an input whose wait the core does not own (or no longer holds) end nothing. A
// second settle releases nothing more, and the agents' release on the next load then starts the
// input at most once: once where nothing holds its agent any more (starts), never while w holds k.
func TestSettleReleasesOnlyTheBlockingAttester(t *testing.T) {
	for _, tc := range []struct {
		name        string
		edit        func(*State)
		wantRelease bool
		starts      int
	}{
		{name: "shared agent", wantRelease: true, starts: 1},
		// While a task verifies nothing rejoins (aTaskVerifies): the shared-agent cycle keeps w's
		// run, and u stays waiting for k. The case above, with no verifier, is its control.
		{name: "a task verifies", edit: func(s *State) {
			s.Tasks = append(s.Tasks, Task{ID: "m", State: TaskVerifying, At: 1, Pass: 1, PassedHead: "m0",
				Line: []LineStep{{Phase: Merging, Role: Merger, Claim: "cm", Agent: "km"}}})
		}},
		{name: "separate agent", edit: func(s *State) {
			s.Tasks[0].Line[0].Agent = "other"
			s.AgentWaiters[0].Agent = "other"
		}, starts: 1},
		{name: "another input", edit: func(s *State) {
			s.Tasks[1].Needs = []string{"v"}
			s.Tasks[1].JoinedInputs = []Input{{Key: "v", Head: "v0"}}
			s.Tasks = append(s.Tasks, Task{ID: "v", State: TaskDone, At: 1, Pass: 1, PassedHead: "v0",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "cv", Agent: "kv", Implements: true}}})
		}},
		{name: "no open run", edit: func(s *State) { s.OpenRuns = nil }},
		{name: "a wait the core does not own", edit: func(s *State) { s.AgentWaiters[0].Episode = 0 }},
		{name: "a wait of another generation", edit: func(s *State) { s.AgentWaiters[0].Generation = 2 }},
		{name: "a wait the issue's children hold", edit: func(s *State) { s.AgentWaiters[0].ChildrenHeld = true }},
		// w's own pull request merged to main: a task that implements nothing rejoins without
		// replaying its merged work, so it is released as an attester whose work is open is, and on
		// another agent it keeps its run.
		{name: "attester on main", edit: func(s *State) { s.Tasks[1].PullState = PullRequestMerged }, wantRelease: true, starts: 1},
		{name: "attester on main on another agent", edit: func(s *State) {
			s.Tasks[1].PullState = PullRequestMerged
			s.Tasks[0].Line[0].Agent = "other"
			s.AgentWaiters[0].Agent = "other"
		}, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := attesterAgentCycle()
			if tc.edit != nil {
				tc.edit(&s)
			}
			before := s.Tasks[1]
			got, effects := Step(s, NewSettle(200))
			want := before
			if tc.wantRelease {
				want.Wait, want.Pass, want.JoinAttempt = WaitJoin, before.Pass+1, before.JoinAttempt+1
			}
			if !reflect.DeepEqual(got.Tasks[1], want) {
				t.Fatalf("w after the settle = %+v, want %+v", got.Tasks[1], want)
			}
			joins, ends := countOf(effects, joinOf("w")), countOf(effects, endOf("w"))
			heldW := slices.ContainsFunc(reloaded(got).RunningAgents, func(o AgentOccupant) bool { return o.Task == "w" })
			ofW := func(s State) ([]OpenRun, []Owed) {
				var runs []OpenRun
				var owed []Owed
				for _, r := range s.OpenRuns {
					if r.Task == "w" {
						runs = append(runs, r)
					}
				}
				for _, o := range s.Owed {
					if o.Task == "w" {
						owed = append(owed, o)
					}
				}
				return runs, owed
			}
			runsW, owedW := ofW(got)
			runsIn, owedIn := ofW(s)
			if tc.wantRelease {
				if joins != 1 || ends != 1 || heldW || len(runsW) != 0 || len(owedW) != 0 {
					t.Fatalf("w's release: joins=%d ends=%d holds k=%t open runs=%+v owed=%+v, want one join, one end, k and "+
						"its run let go and its owed task withdrawn; effects=%+v", joins, ends, heldW, runsW, owedW, effects)
				}
			} else if joins != 0 || ends != 0 || !heldW || !reflect.DeepEqual(runsW, runsIn) || !reflect.DeepEqual(owedW, owedIn) {
				t.Fatalf("w kept: joins=%d ends=%d holds k=%t open runs=%+v owed=%+v, want w's runs, its hold of k and its "+
					"owed task untouched; effects=%+v", joins, ends, heldW, runsW, owedW, effects)
			}
			again, repeated := Step(got, NewSettle(300))
			if !reflect.DeepEqual(again.Tasks[1], got.Tasks[1]) || countOf(repeated, joinOf("w")) != 0 || countOf(repeated, endOf("w")) != 0 {
				t.Fatalf("a second settle moved w again: w=%+v effects=%+v", again.Tasks[1], repeated)
			}
			freed, starts := Step(reloaded(again), NewAgentAvailable(400, 3))
			if n := countOf(starts, oweOf("u")); n != tc.starts {
				t.Fatalf("u's starts at the agents' release = %d, want %d; effects=%+v", n, tc.starts, starts)
			}
			if _, more := Step(freed, NewAgentAvailable(500, 3)); countOf(more, oweOf("u")) != 0 {
				t.Fatalf("a second release of the agents started u again: %+v", more)
			}
		})
	}
}

// A return the settle itself makes waits for the agent an attester of the returned task holds, and
// the same settle releases that attester (the return pass runs before the release): u passed at
// u0, and no run of it stands at its place in generation 3, so the return pass sends it back to its
// implementation step, where w holds its agent k in an open run testing u0.
func TestASettlesOwnReturnReleasesItsBlockingAttester(t *testing.T) {
	s := attesterAgentCycle()
	s.Tasks[0].State, s.Tasks[0].Wait = TaskPassed, ""
	s.AgentWaiters = nil
	got, effects := Step(s, NewSettle(200))
	if u := got.Tasks[0]; u.State != TaskRunning || u.Wait != WaitAgent || u.Pass != 2 {
		t.Fatalf("u after the settle = %+v, want it returned to its implementation, waiting for k", u)
	}
	if w := got.Tasks[1]; w.Wait != WaitJoin || w.JoinAttempt != 2 || countOf(effects, joinOf("w")) != 1 || countOf(effects, endOf("w")) != 1 {
		t.Fatalf("w after the settle = %+v, want it rejoined and its run ended in the same settle; effects=%+v", w, effects)
	}
	if _, starts := Step(reloaded(got), NewAgentAvailable(300, 3)); countOf(starts, oweOf("u")) != 1 {
		t.Fatalf("u's starts at the agent's release = %+v, want one", starts)
	}
}

// A settle ends every run it drops from OpenRuns with a stopped end_step naming that run, where no
// move of the settle ended it. The case: w also has an older generation's run at its place, which
// the settle's first run end ends; the release then makes w's current run over, and the run end
// after the release must end it too, not take the first run end's end of the older run (same task
// and place) for a move's end of this one. The control has no older run.
func TestSettleEndsEveryRunItDrops(t *testing.T) {
	older := OpenRun{Generation: 2, Task: "w", Place: 1, Role: Tester, Claim: "cw", Entry: 1}
	for _, tc := range []struct {
		name  string
		older bool
	}{
		{name: "an older generation's run of the released attester", older: true},
		{name: "no older run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := attesterAgentCycle()
			if tc.older {
				s.OpenRuns = append([]OpenRun{older}, s.OpenRuns...)
			}
			got, effects := Step(s, NewSettle(200))
			for _, r := range s.OpenRuns {
				if slices.Contains(got.OpenRuns, r) {
					continue
				}
				if n := countOf(effects, func(e Effect) bool {
					return e.Kind == EffectEndStep && e.Step.Result == ResultStopped && e.Step.Generation == r.Generation &&
						e.Step.Task == r.Task && e.Step.Place == r.Place && e.Step.Role == r.Role && e.Step.Claim == r.Claim &&
						e.Step.Entry == r.Entry
				}); n != 1 {
					t.Fatalf("the settle dropped run %+v with %d stopped ends of it, want one; effects=%+v", r, n, effects)
				}
			}
			if slices.ContainsFunc(got.OpenRuns, func(r OpenRun) bool { return r.Task == "w" }) {
				t.Fatalf("w's runs after its release = %+v, want none", got.OpenRuns)
			}
		})
	}
}
