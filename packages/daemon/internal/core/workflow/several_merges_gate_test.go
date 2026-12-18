package workflow

import (
	"slices"
	"testing"
)

// withOther is mergingTask with a second task o whose line merges too, running at its implementation
// step, so it is neither done nor on main; where mNeeds, m needs o, so m reads o's head.
func withOther(mNeeds bool) State {
	return with(mergingTask(), func(s *State) {
		s.Tasks = append(s.Tasks, Task{ID: "o", Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-o", Implements: true},
			{Phase: Testing, Role: Tester, Claim: "LEG-7/tester-o", Attests: true},
			{Phase: Retro, Role: Implementer, Claim: "LEG-7/impl-o"},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}, At: 1, State: TaskRunning})
		if mNeeds {
			s.Tasks[0].Needs = []string{"o"}
		}
	})
}

// The merge's gate of a task waits only for the tasks it reads (CHECK's statement (1),
// Attest.lean's mergeAttested on infra-6532/several-merges): m and o each merge by themselves and
// neither needs the other, so o, still at work, holds no gate of m, and m's pass moves m into its
// retro, as it does where m is the plan's one task. Where m needs o, o is read by m and still keeps
// the gate shut, and m waits for attestation.
//
// The fault is the gate of the release before, which waits for every other task of the plan: under
// it two tasks that merge by themselves wait for each other's done, which each reaches only at its
// own merge, so neither merges. Its control is that gate, under which the first row fails.
func TestTheMergeGateWaitsOnlyForTheTasksItReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mNeeds bool
		at     int64
		wait   string
	}{
		{name: "o merges by itself and m does not read it", at: 3},
		{name: "m needs o", mNeeds: true, at: 2, wait: WaitAttestation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := Step(withOther(tc.mNeeds), NewReport(200, mReport(false)))
			m, _ := taskOf(got.Tasks, "m")
			if m.At != tc.at || m.Wait != tc.wait {
				t.Fatalf("m after its tester's pass stands at place %d waiting %q, want place %d waiting %q", m.At, m.Wait, tc.at, tc.wait)
			}
			if o, _ := taskOf(got.Tasks, "o"); o.At != 1 || o.State != TaskRunning {
				t.Fatalf("o after m's pass stands at place %d %s, want place 1 running: m's pass moves no other task", o.At, o.State)
			}
		})
	}
}

// gateOpensOnU is an attesting plan of u and m, each merging by itself, m needing u: u's own pull
// request #11 merged and u is done; m passed its tester's step at m1, its own pull request #12 open
// at m1, and waits for attestation at that step, its tester's pass recorded, while the state holds
// the issue's last pull request, u's merged #11 (the loader's read for u's merger's completion).
// m's next place is its merge.
func gateOpensOnU() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestMerged, Head: "u1", Number: 11, Task: "u", Repo: "acme/widgets"},
		MovedAt:     100,
		Tasks: []Task{
			{ID: "m", Needs: []string{"u"}, Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
				{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
				{Phase: Merging, Role: Merger, Claim: cMerger},
			}, At: 2, State: TaskRunning, Wait: WaitAttestation, PassedHead: "m1", JoinedHead: "m1",
				JoinedInputs: []Input{{Key: "head:m", Head: "m1"}, {Key: "u", Head: "u1"}}, PullState: PullRequestOpen, PullHead: "m1"},
			{ID: "u", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-u", Implements: true},
				{Phase: Merging, Role: Merger, Claim: cMerger},
			}, At: 2, State: TaskDone, PassedHead: "u1", PullState: PullRequestMerged, PullHead: "u1"},
		},
		Rows: []Row{{Task: "m", Place: 2, Role: Tester, Claim: cTester, Commit: "m1", Verdict: VerdictPass, Summary: "tests pass",
			Record: "rec-m", Version: 1, Report: testBody, Session: "s-tester", Completed: 200}},
		Runs: []Run{
			{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true},
			{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
		Evidence: []Attestation{{Task: "m", Attester: "m", Position: 2, Entry: 1, SourceHead: "m1", ReadHead: "m1", Verdict: VerdictPass, Report: "rec-m"}},
	}
}

// A merge is taken at a task's move into its merge only from that task's own pull request (CHECK's
// take rule, Witnesses/MergeTakenOffMain on infra-6532/guarantee-done-kept): the settle opens m's
// gate, as u, which m reads, is done, and m moves into its merge with the state holding u's merged
// #11. m's own #12 is open, so the move owes m's merger its merge, and m stands running there, not
// in verifying with its own work off main.
//
// The fault: takesMergeAtMove reading the state's pull request whatever task it is of, under which
// the move takes u's merge as m's, m goes to verifying, and its merger is owed nothing.
func TestAMergeIsTakenAtAMoveOnlyFromTheTasksOwnPullRequest(t *testing.T) {
	t.Parallel()
	got, effects := Step(gateOpensOnU(), NewSettle(300))
	m, _ := taskOf(got.Tasks, "m")
	if m.At != 3 || m.State != TaskRunning {
		t.Fatalf("m after the settle stands at place %d %s, want place 3, its merge, running; effects = %+v", m.At, m.State, effects)
	}
	owed := false
	for _, effect := range effects {
		if effect.Kind == EffectTakeMerge {
			t.Fatalf("the settle took the merge of %+v at m's move, want none: #11 is u's; effects = %+v", effect.Merge, effects)
		}
		owed = owed || effect.Kind == EffectOweTask && effect.Owe.Task == "m" && effect.Owe.Role == Merger && effect.Owe.Place == 3
	}
	if !owed {
		t.Fatalf("the settle owes m's merger nothing at m's merge; effects = %+v", effects)
	}
}

// gatedInput is an attesting plan of a, b and c: a merges by itself, its one step, the implementer's,
// passed at a1, its own pull request open there, and it waits at its merge's gate for attestation; b
// passed at b1; c needs both and runs `tester` alone, so it attests both, its join of attempt 1
// holding a1 and b1 and its tester's run given at entry 1.
func gatedInput() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		MovedAt: 100,
		Tasks: []Task{
			{ID: "a", Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: cImplA, Implements: true},
				{Phase: Merging, Role: Merger, Claim: cMerger},
			}, At: 1, State: TaskRunning, Wait: WaitAttestation, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"},
			{ID: "b", Line: implementing(cImplB), At: 1, State: TaskPassed, PassedHead: "b1", JoinedHead: "b1",
				JoinedInputs: []Input{{Key: "head:b", Head: "b1"}}},
			{ID: "c", Needs: []string{"a", "b"}, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}},
				At: 1, State: TaskRunning, JoinedHead: "c1", JoinedInputs: bothInputs, JoinAttempt: 1},
		},
		Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Commit: "a1", Summary: "implemented", Completed: 90}},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 2, Given: true},
			{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
	}
}

// An attester covers an input that waits at its merge's gate, and its pass opens that gate (CHECK's
// inputPassed): c's pass of a1 and b1 is taken, its evidence of a and b kept, and the settle after
// it moves a from its gate into its merge, owing its merger. A failure of c that names a returns a,
// its gate wait withdrawn, to its implementation step, its pass counted.
//
// The fault is the readers of the release before, which take an input only where its steps passed
// (stepsPassed): c's pass is refused as reading an input still at work, so a waits at its gate for
// c and c for a; and c's failure of a returns nothing.
func TestAnAttesterCoversAndReturnsAnInputAtItsMergesGate(t *testing.T) {
	t.Parallel()
	t.Run("a pass covers a and opens its gate", func(t *testing.T) {
		passed, effects := Step(gatedInput(), NewReport(200, cReport(nil)))
		for _, effect := range effects {
			if effect.Kind == EffectRefuse {
				t.Fatalf("c's pass while a waits at its gate was refused %+v, want it taken", effect.Refuse)
			}
		}
		for _, input := range []string{"a", "b"} {
			if !slices.ContainsFunc(passed.Evidence, func(a Attestation) bool { return a.Task == input && a.Attester == "c" && a.Verdict == VerdictPass }) {
				t.Fatalf("after c's pass the evidence = %+v, want c's pass of %s", passed.Evidence, input)
			}
		}
		settled, effects := Step(passed, NewSettle(300))
		a, _ := taskOf(settled.Tasks, "a")
		if a.At != 2 || a.State != TaskRunning || a.Wait != "" {
			t.Fatalf("a after the settle stands at place %d %s waiting %q, want place 2, its merge, running; effects = %+v", a.At, a.State, a.Wait, effects)
		}
	})
	t.Run("a failure that names a returns it", func(t *testing.T) {
		failed, effects := Step(gatedInput(), NewReport(200, cReport(func(r *Report) { cFail(r); r.FailedTasks = []string{"a"} })))
		a, _ := taskOf(failed.Tasks, "a")
		if a.At != 1 || a.Wait != "" || a.Pass != 1 {
			t.Fatalf("a after c's failure of it stands at place %d waiting %q at pass %d, want place 1, its implementation, no wait, pass 1; effects = %+v",
				a.At, a.Wait, a.Pass, effects)
		}
	})
}

// mergingAttester is an attesting plan of a, which implements and passed at a1, and m, which merges
// by itself, implements nothing and runs `tester`, so it attests a: m's join of attempt 1 holds a1,
// its tester's run is given at entry 1, and a's own pull request is open at a1.
func mergingAttester() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		MovedAt: 100,
		Tasks: []Task{
			{ID: "a", Line: implementing(cImplA), At: 1, State: TaskPassed, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestOpen, PullHead: "a1"},
			{ID: "m", Needs: []string{"a"}, Line: []LineStep{
				{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
				{Phase: Merging, Role: Merger, Claim: cMerger},
			}, At: 1, State: TaskRunning, JoinedHead: "m1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1},
		},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "m", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
	}
}

// A task's wait says which of the two it waits for: a merging task at its merge's gate waits with
// WaitAttestation (passAttested), and an attester that returned the inputs it failed waits with
// WaitReturned (returnAttested). Only the gate's wait makes a merging task count as passed for its
// readers (gatedPassed): m, which merges and attests a, fails a, so a goes back to its implementer
// and m waits returned, read as passed by nothing.
//
// The fault is the one wait value of the release before: m, waiting with the gate's own value,
// reads as a task at its gate, so a task that needs m joins its unfinished work (the model's fault
// ReturnedWait, with Faults/GatedInputJoin).
func TestAnAttesterThatReturnedItsInputsWaitsReturnedAndIsNotPassed(t *testing.T) {
	t.Parallel()
	fails := mReport(false)
	fails.Verdict, fails.FailedTasks, fails.Summary = VerdictFail, []string{"a"}, "a fails."
	failed, effects := Step(mergingAttester(), NewReport(200, fails))
	a, _ := taskOf(failed.Tasks, "a")
	m, _ := taskOf(failed.Tasks, "m")
	switch {
	case a.At != 1 || a.State != TaskRunning:
		t.Fatalf("a after m's failure of it stands at place %d %s, want place 1, its implementation, running; effects = %+v", a.At, a.State, effects)
	case m.Wait != WaitReturned:
		t.Fatalf("m after its failure waits %q, want %q: it waits for the inputs it returned, not at its merge's gate", m.Wait, WaitReturned)
	case gatedPassed(m):
		t.Fatal("m, waiting for the inputs it returned, reads as passed at its merge's gate: a task that needs it would join its unfinished work")
	}
}
