package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// mergeLine is a line that implements on claim impl and merges on the issue's merger.
func mergeLine(impl string) []LineStep {
	return []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: impl, Implements: true},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}
}

// owesMergerTo counts the owe_task effects that owe task's merger its start.
func owesMergerTo(effects []Effect, task string) int {
	n := 0
	for _, effect := range effects {
		if effect.Kind == EffectOweTask && effect.Owe.Task == task && effect.Owe.Role == Merger {
			n++
		}
	}
	return n
}

// Two merges of one plan run their merger one at a time on the merger's one agent (D4): a stands at
// its merge with its merger at work, b's implementer passes and b's move into its merge waits for
// that agent with no start owed; a's take releases the agent, and b's merger is owed once, and
// never twice. The merger's identity comes from the tasks whether or not the loader knows the
// running agents, since the record reads a task at its merge as running its implementer's agent.
// Its control is the merge's exemption from every wait, under which b's merger is owed at once while
// a's merger still works.
func TestTwoMergesOfOnePlanShareTheirMergersAgentOneAtATime(t *testing.T) {
	t.Parallel()
	pass := Report{Key: "impl-b-pass", Claim: cImplB, Role: Implementer, Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "b1", Record: "rec-impl-b", Version: 1, Body: implBody, Session: "s-impl-b"}
	for _, tc := range []struct {
		name  string
		known bool
	}{{"occupancy from tasks", false}, {"occupancy with the record's running agents", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
				PullRequest: PullRequest{State: PullRequestOpen, Head: "b1", Number: 12, Task: "b"},
				Tasks: []Task{
					{ID: "a", Line: mergeLine(cImplA), At: 2, State: TaskRunning, PassedHead: "a1"},
					{ID: "b", Line: mergeLine(cImplB), At: 1, State: TaskRunning, PullState: PullRequestOpen, PullHead: "b1"},
				},
				Runs: []Run{
					{Task: "a", Place: 2, Role: Merger, Claim: cMerger, Entry: 1, Given: true},
					{Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 1, Given: true},
				}, LastEffect: 10,
			}
			if tc.known {
				s.RunningAgentsKnown = true
				s.RunningAgents = []AgentOccupant{{Task: "a", Place: 2, ClaimAgent: cImplA}, {Task: "b", Place: 1, ClaimAgent: cImplB}}
			}
			waiting, effects := Step(s, NewReport(200, pass))
			b, _ := taskOf(waiting.Tasks, "b")
			if b.At != 2 || b.Wait != WaitAgent || owesMergerTo(effects, "b") != 0 {
				t.Fatalf("b stands at %d waiting %q, its merger owed %d times; want it waiting at its merge with no start while a's merger works",
					b.At, b.Wait, owesMergerTo(effects, "b"))
			}
			freed := with(waiting, func(s *State) {
				s.Tasks[0].State = TaskDone
				s.RunningAgents = slices.DeleteFunc(slices.Clone(s.RunningAgents), func(o AgentOccupant) bool { return o.Task == "a" })
			})
			started, effects := Step(freed, NewAgentAvailable(300, 3))
			b, _ = taskOf(started.Tasks, "b")
			if b.Wait != "" || owesMergerTo(effects, "b") != 1 {
				t.Fatalf("after a's take released the agent, b waits %q and its merger is owed %d times; want one start and no wait", b.Wait, owesMergerTo(effects, "b"))
			}
			if _, effects = Step(started, NewAgentAvailable(301, 3)); owesMergerTo(effects, "b") != 0 {
				t.Fatalf("a repeat of the agent's release owes b's merger again: %+v", effects)
			}
		})
	}
	// A merge GitHub already made starts no merger, so it neither waits for the agent nor holds it.
	t.Run("a merge already made neither waits nor holds", func(t *testing.T) {
		s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
			PullRequest: PullRequest{State: PullRequestMerged, Head: "b1", Repo: "o/r", Number: 12, Task: "b"},
			Tasks: []Task{
				{ID: "a", Line: mergeLine(cImplA), At: 2, State: TaskRunning, PassedHead: "a1"},
				{ID: "b", Line: mergeLine(cImplB), At: 1, State: TaskRunning, PullState: PullRequestMerged, PullHead: "b1",
					PullRepo: "o/r", PullNumber: 12},
			},
			Runs: []Run{
				{Task: "a", Place: 2, Role: Merger, Claim: cMerger, Entry: 1, Given: true},
				{Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 1, Given: true},
			}, LastEffect: 10,
		}
		taken, effects := Step(s, NewReport(200, pass))
		b, _ := taskOf(taken.Tasks, "b")
		if b.At != 2 || b.Wait != "" || b.State != TaskDone || !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge }) {
			t.Fatalf("b stands %s at %d waiting %q; want its merge already made taken, done at its merge with no wait", b.State, b.At, b.Wait)
		}
	})
}

// A take before the last ends its task and not the issue (D2): two tasks merge by themselves, a's
// merge already made is taken at its move into its merge while b still works, so a stands done at its
// merge, owes its merger's completion where its merger ran, and the issue keeps working b; b's own
// take, the last, stands b in verifying. The same report sent again changes nothing. Its control is
// the take that stands every task it takes in verifying, under which a verifies while b works.
func TestAMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	second := Task{ID: "b", Line: line(), At: 2, State: TaskRunning, PassedHead: "b1"}
	start := with(mergedAtRetro(), func(s *State) {
		s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
		s.Tasks = append(s.Tasks, second)
	})
	first, effects := Step(start, NewReport(300, retroReport(4, "fit")))
	a, _ := taskOf(first.Tasks, "a")
	b, _ := taskOf(first.Tasks, "b")
	if a.At != 6 || a.State != TaskDone || b.State != TaskRunning || b.At != 2 {
		t.Fatalf("after a's take a stands %s at %d and b %s at %d; want a done at its merge and b still at work", a.State, a.At, b.State, b.At)
	}
	if !reflect.DeepEqual(first.MergerOwed, []MergerDebt{{Task: "a", Entry: 1}}) {
		t.Fatalf("after a's take the merger debts are %+v; want a's alone, at its merger's entry 1", first.MergerOwed)
	}
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge && e.Step.Task == "a" }) {
		t.Fatalf("a's move into its merge took no merge: %+v", effects)
	}
	again, effects := Step(first, NewReport(400, retroReport(4, "fit")))
	if !reflect.DeepEqual(again.Tasks, first.Tasks) || !reflect.DeepEqual(again.MergerOwed, first.MergerOwed) ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge }) {
		t.Fatalf("the same report sent again moved the tasks to %+v, debts %+v, effects %+v; want nothing taken again", again.Tasks, again.MergerOwed, effects)
	}
	last := with(first, func(s *State) {
		s.Tasks[1].At, s.Tasks[1].PullState, s.Tasks[1].PullRepo, s.Tasks[1].PullNumber = 6, PullRequestMerged, "acme/widgets", 13
	})
	bAt := last.Tasks[1]
	bAt.At = 5
	last.Tasks[1] = bAt
	last.Runs = append(last.Runs, Run{Task: "b", Place: 5, Role: Implementer, Claim: cImplementer, Entry: 3, Given: true})
	bRetro := retroReport(5, "fit")
	bRetro.Key, bRetro.Task, bRetro.Entry = "retro-b", "b", 3
	verified, _ := Step(last, NewReport(500, bRetro))
	if b, _ := taskOf(verified.Tasks, "b"); b.State != TaskVerifying || b.At != 6 {
		t.Fatalf("after b's take, the last, b stands %s at %d; want it in verifying at its merge", b.State, b.At)
	}
	if a, _ := taskOf(verified.Tasks, "a"); a.State != TaskDone {
		t.Fatalf("b's take moved a to %s; want a done as its own take left it", a.State)
	}
}

// Each merger's completion clears only its own task's debt and keeps a receipt that names that task:
// a merged first, b last, each with its merger's run; a's completion leaves b's debt owed, its repeat
// from a claim that serves no run is answered already recorded while the issue verifies over b, and
// b's completion clears b's debt. Its control is the one-bit debt, which a's completion clears for
// both.
func TestEachMergerCompletionClearsOnlyItsTask(t *testing.T) {
	t.Parallel()
	s := with(verifying(), func(s *State) {
		a := s.Tasks[0]
		a.State, a.PullState, a.PullHead, a.PullRepo, a.PullNumber = TaskDone, PullRequestMerged, "m1", "acme/widgets", 11
		b := a
		b.ID, b.State, b.PullHead, b.PullNumber = "b", TaskVerifying, "m2", 12
		s.Tasks = []Task{a, b}
		s.Runs = append(s.Runs, Run{Task: "b", Place: 6, Role: Merger, Claim: cMerger, Entry: 2, Given: true})
		s.MergerOwed = []MergerDebt{{Task: "a", Entry: 1}, {Task: "b", Entry: 2}}
	})
	first, _ := Step(s, NewReport(200, mergerReport()))
	if !reflect.DeepEqual(first.MergerOwed, []MergerDebt{{Task: "b", Entry: 2}}) {
		t.Fatalf("after a's merger completed, the debts are %+v; want b's alone", first.MergerOwed)
	}
	if !reflect.DeepEqual(first.Receipts, []MergerReceipt{{Claim: cMerger, Commit: "m1", Generation: 3, Entry: 1, Task: "a"}}) {
		t.Fatalf("after a's merger completed, the receipts are %+v; want a's at entry 1, naming a", first.Receipts)
	}
	_, effects := Step(first, NewReport(210, mergerRepeat(3, "m1", holdsNoTask(3, Verifying))))
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse && e.Refuse.Code == "HANDOFF_ALREADY_RECORDED" }) {
		t.Fatalf("a's completion sent again from a claim that serves no run was not answered by its receipt: %+v", effects)
	}
	b := mergerReport()
	b.Key, b.Task, b.Entry, b.Commit = "merger-b", "b", 2, "m2"
	last, _ := Step(first, NewReport(220, b))
	if len(last.MergerOwed) != 0 {
		t.Fatalf("after b's merger completed, the debts are %+v; want none", last.MergerOwed)
	}
	if len(last.Receipts) != 2 || last.Receipts[1] != (MergerReceipt{Claim: cMerger, Commit: "m2", Generation: 3, Entry: 2, Task: "b"}) {
		t.Fatalf("after b's merger completed, the receipts are %+v; want a's and b's, each naming its task", last.Receipts)
	}
}
