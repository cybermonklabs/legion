package workflow

import (
	"slices"
	"testing"
)

// When a task listed in another task's attests is returned and its implementation step passes
// again, each attester of it rejoins at its first attesting step at or after its last
// implementation step, a finished attester included (R24). The rule reads
// step reports, not heads: the return of a and the pass of its repair.
//
// x implements, then tests, and lists a in attests; its tester passed a at a1. c's tester fails a,
// done and not on main, which returns a to its implementer; a's repair passes. Each finished x, passed,
// done or waiting for its attestation at its merge's gate (its tester, the last step before its retro
// and merge), rejoins at its tester (place 2) at its next join attempt, and a join of that step is
// asked. The controls stay where they stand: an x whose work is on main, and an x that lists b, which
// no one returned. An attester that still runs a step is the settle's to rejoin, not this rule's.
//
// The fault it catches: no rule rejoins an implementing attester that finished, so x keeps an
// attestation of a1 after a passes at a2 (only a running attester rejoins, staleListedJoin).
func TestAReturnedInputsRepairRejoinsEachFinishedAttesterAtItsFirstAttestingStep(t *testing.T) {
	t.Parallel()
	line := []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: "LEG-7/impl-x", Implements: true},
		{Phase: Testing, Role: Tester, Claim: "LEG-7/tester-x", Attests: true},
	}
	merging := slices.Concat(line, []LineStep{
		{Phase: Retro, Role: Implementer, Claim: "LEG-7/impl-x"},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	})
	for _, tc := range []struct {
		name    string
		x       Task
		rejoins bool
	}{
		{name: "a passed attester rejoins", rejoins: true,
			x: Task{Line: line, At: 2, State: TaskPassed}},
		{name: "a done attester rejoins", rejoins: true,
			x: Task{Line: line, At: 2, State: TaskDone}},
		{name: "an attester waiting for its attestation at its merge's gate rejoins", rejoins: true,
			x: Task{Line: merging, At: 2, State: TaskRunning, Wait: WaitAttestation, PullState: PullRequestOpen, PullHead: "x1"}},
		{name: "an attester whose work is on main stays",
			x: Task{Line: line, At: 2, State: TaskDone, PullState: PullRequestMerged, PullHead: "x1"}},
		{name: "an attester of b, which no one returned, stays",
			x: Task{Line: line, At: 2, State: TaskPassed, AttestationTargets: []string{"b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := tc.x
			x.ID, x.PassedHead, x.JoinedHead, x.JoinAttempt = "x", "x1", "x1", 1
			if x.AttestationTargets == nil {
				x.AttestationTargets = []string{"a"}
			}
			listed := x.AttestationTargets[0]
			x.JoinedInputs = []Input{{Key: listed, Head: listed + "1"}, {Key: "head:x", Head: "x1"}}
			start := with(doneAttesting(PullRequestOpen, PullRequestOpen), func(s *State) {
				s.Tasks = append(s.Tasks, x)
				s.Runs = append(s.Runs,
					Run{Task: "x", Place: 1, Role: Implementer, Claim: "LEG-7/impl-x", Entry: 5, Given: true},
					Run{Task: "x", Place: 2, Role: Tester, Claim: "LEG-7/tester-x", Entry: 6, Given: true})
				s.Evidence = append(s.Evidence, Attestation{Task: listed, Attester: "x", Position: 2, Entry: 6, Attempt: 1,
					SourceHead: listed + "1", ReadHead: "x1", Verdict: VerdictPass, Report: "rec-x"})
			})
			got, effects := Step(start, NewReport(200, cFails("a")))
			if a := taskIn(t, got, "a"); a.State != TaskRunning || a.At != 1 {
				t.Fatalf("c's failure left a %s at %d, want it returned to its implementation step (the premise)", a.State, a.At)
			}
			if after := taskIn(t, got, "x"); after.State != x.State || after.At != x.At || after.JoinAttempt != 1 {
				t.Fatalf("a's return moved x to %s at %d (attempt %d), want it where it stood until a passes again",
					after.State, after.At, after.JoinAttempt)
			}
			owe := effects[slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask && f.Owe.Task == "a" })].Owe
			got.PullRequest = PullRequest{State: PullRequestOpen, Head: "a2", Number: 11, Task: "a"}
			changeTask(t, &got, "a", func(a *Task) { a.PullHead = "a2" })
			repair := Report{Key: "a-impl", Claim: cImplA, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: owe.Entry,
				Commit: "a2", Summary: "implemented", Body: implBody, Record: "rec-a", Version: 2, Session: "s-impl-a"}
			got, effects = Step(got, NewReport(300, repair))
			if a := taskIn(t, got, "a"); a.State != TaskPassed || a.PassedHead != "a2" {
				t.Fatalf("after its repair a is %s at passed head %s, want passed at a2 (the premise)", a.State, a.PassedHead)
			}
			after := taskIn(t, got, "x")
			joined := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectJoin && e.Join.Task == "x" && e.Join.Place == 2 && e.Join.Role == Tester && e.Join.Attempt == 2
			})
			if tc.rejoins && (after.State != TaskRunning || after.At != 2 || after.Wait != WaitJoin || after.JoinAttempt != 2 || !joined) {
				t.Fatalf("after a's repair x is %s at %d waiting for %q (attempt %d), join asked %t; want it running at its tester, waiting for its join at attempt 2: %+v",
					after.State, after.At, after.Wait, after.JoinAttempt, joined, effects)
			}
			if !tc.rejoins && (after.State != x.State || after.At != x.At || after.JoinAttempt != 1 || joined) {
				t.Fatalf("after a's repair x is %s at %d (attempt %d), join asked %t; want it left %s at %d",
					after.State, after.At, after.JoinAttempt, joined, x.State, x.At)
			}
		})
	}
}
