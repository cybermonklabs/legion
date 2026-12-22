package workflow

import (
	"slices"
	"testing"
)

// The reviewers' case of the issue's final move (R24, never close over a pending attestation): task
// b, which does not merge, passes its last step by its tester's ordinary report, and the ancestry
// read of its own head is asked and not answered, so b stands passed with no recorded wait. Then a's
// own pull request, merged to main, is taken at a's merge, an independent merge. The take is early:
// a is done at its merge and the issue does not enter verifying, since b is not done. Once the read
// of b's head answers, the settle makes b done and moves the issue into verifying over a, with no
// other merge.
//
// The fault it catches: a final move that counts a passed task finished (stepsPassed), under which
// a's take enters verifying before b's read lands.
func TestAnIndependentMergeBesideATaskWhoseReadIsPendingWaitsForIt(t *testing.T) {
	t.Parallel()
	start := with(s5MergeStanding(), func(s *State) {
		s.Attests = true
		s.Tasks = append(s.Tasks, Task{ID: "b", Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-b", Implements: true},
			{Phase: Testing, Role: Tester, Claim: "LEG-7/tester-b", Attests: true},
		}, At: 2, State: TaskRunning, PassedHead: "b1", JoinedHead: "b1", JoinAttempt: 1,
			PullState: PullRequestOpen, PullHead: "b1"})
		s.Runs = append(s.Runs,
			Run{Task: "b", Place: 1, Role: Implementer, Claim: "LEG-7/impl-b", Entry: 7, Given: true},
			Run{Task: "b", Place: 2, Role: Tester, Claim: "LEG-7/tester-b", Entry: 8, Given: true})
	})
	report := Report{Key: "b-pass", Claim: "LEG-7/tester-b", Role: Tester, Task: "b", Generation: 3, Serving: 3, Entry: 8, Commit: "b1",
		Verdict: VerdictPass, Summary: "tests pass", Body: testBody, Record: "rec-b", Version: 1, Session: "s-tester-b",
		Read: AttestationRead{Task: "b", Position: 2, Entry: 8, Attempt: 1, Head: "b1", Inputs: []Input{{Key: "b", Head: "b1"}}}}
	passed, effects := s5Step(t, start, NewReport(200, report))
	b := taskIn(t, passed, "b")
	if b.State != TaskPassed || b.Wait != "" || b.ReadComparedKnown {
		t.Fatalf("after b's tester's report b is %s waiting for %q (read known %t), effects %v; want passed, no recorded wait, its read asked and not answered",
			b.State, b.Wait, b.ReadComparedKnown, effectKinds(effects))
	}
	if !slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectReadInputs && e.Inputs.Task == "b" }) {
		t.Fatalf("b's pass asked no read of its own head: %v", effectKinds(effects))
	}

	taken, effects := s5Step(t, passed, s5MergeFact(CauseMergeRecheck, passed.PullRequest))
	s5RequireTake(t, effects, s5Key7)
	if a := taskIn(t, taken, "a"); a.State != TaskDone || slices.Contains(effectKinds(effects), EffectEnterVerifying) {
		t.Fatalf("the take of a's merge beside b, whose read is pending, left a %s and emitted %v; want a done and no verifying", a.State, effectKinds(effects))
	}

	answered := with(taken, func(s *State) {
		i, _ := taskIndex(s.Tasks, "b")
		s.Tasks[i].JoinedInputs = []Input{{Key: "head:b", Head: "b1"}}
		s.Tasks[i].ReadCompared, s.Tasks[i].ReadComparedKnown = nil, true
	})
	moved, effects := s5Step(t, answered, NewSettle(400))
	if b := taskIn(t, moved, "b"); b.State != TaskDone || !slices.Contains(effectKinds(effects), EffectEnterVerifying) {
		t.Fatalf("once b's read answers, b is %s and the settle emitted %v; want b done and the issue entering verifying", b.State, effectKinds(effects))
	}
}
