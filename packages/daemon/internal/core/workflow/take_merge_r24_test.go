package workflow

import (
	"slices"
	"testing"
)

func r24State() State {
	s := msBase()
	s.Attests = true
	s.PullRequest = msOwnPull(PullRequestMerged, "a", "a1")
	s.Tasks = []Task{
		{ID: "a", Line: []LineStep{msImplStep("ia"), msMergeStep}, At: 1, State: TaskRunning, Wait: WaitAttestation, PassedHead: "a1",
			JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, PullState: PullRequestMerged, PullHead: "a1",
			PullRepo: "o/r", PullNumber: 12},
		{ID: "c", Line: []LineStep{msTestStep}, At: 1, State: TaskRunning, Needs: []string{"a"}, JoinedHead: "a1",
			JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1},
	}
	s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true, Ended: true},
		{Task: "c", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Rows = []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Commit: "a1", Completed: 150}}
	return s
}

func takesOf(effects []Effect, task string) int {
	n := 0
	for _, e := range effects {
		if e.Kind == EffectTakeMerge && e.Step.Task == task {
			n++
		}
	}
	return n
}

func TestAProtectedMergeOfWorkAwaitingItsIndependentCheckIsDeliveredOnceAndInventsNoPass(t *testing.T) {
	t.Parallel()
	first, effects := Step(r24State(), NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: msOwnPull(PullRequestMerged, "a", "a1")}))
	settled, more := Step(first, NewSettle(310))
	again, repeat := Step(settled, NewPullRequest(320, PullRequestEvent{Task: "a", PullRequest: msOwnPull(PullRequestMerged, "a", "a1")}))
	resettled, last := Step(again, NewSettle(330))
	if got := takesOf(effects, "a") + takesOf(more, "a") + takesOf(repeat, "a") + takesOf(last, "a"); got != 1 {
		t.Fatalf("the merge and its repeat took task a's merge %d times, want once\n  %v", got,
			mergedStandsDump(resettled, slices.Concat(effects, more, repeat, last)))
	}
	if slices.ContainsFunc(resettled.Evidence, func(a Attestation) bool { return a.Task == "a" }) {
		t.Fatalf("the merge recorded evidence for task a: %+v, want none until its independent check reports", resettled.Evidence)
	}
	if c, _ := taskOf(resettled.Tasks, "c"); c.State != TaskRunning || c.At != 1 {
		t.Fatalf("task c, a's independent check, is %s at %d after the merge, want it still running its check", c.State, c.At)
	}
	if aTaskVerifies(resettled.Tasks) || slices.ContainsFunc(slices.Concat(effects, more, repeat, last), func(e Effect) bool { return e.Kind == EffectEnterVerifying }) {
		t.Fatalf("the merge moved the issue to verifying while a's independent check is missing")
	}
	check := NewReport(400, Report{Key: "test-1", Claim: "t", Role: Tester, Task: "c", Generation: 3, Serving: 3, Entry: 1,
		Commit: "a1", Verdict: VerdictPass, Summary: "tests pass", Body: `{"test":1}`, Record: "rec-test", Version: 1, Session: "s-test"})
	checked, after := Step(resettled, check)
	if takesOf(after, "a") != 0 {
		t.Fatalf("c's pass took task a's merge again: %+v", after)
	}
	if !slices.ContainsFunc(checked.Evidence, func(a Attestation) bool { return a.Task == "a" && a.Attester == "c" && a.Verdict == VerdictPass }) {
		t.Fatalf("c's pass against the delivered revision recorded %+v, want a's independent pass", checked.Evidence)
	}
	if !slices.ContainsFunc(after, func(e Effect) bool { return e.Kind == EffectEnterVerifying }) {
		t.Fatalf("c's pass, the last hold, did not move the issue on: %+v", after)
	}
	otherHold := resettled
	otherHold.CloseHeld = true
	_, held := Step(otherHold, check)
	if slices.ContainsFunc(held, func(e Effect) bool { return e.Kind == EffectEnterVerifying }) ||
		!slices.ContainsFunc(held, func(e Effect) bool { return e.Kind == EffectTellCloseHolds }) {
		t.Fatalf("c's pass beside another hold on the close answered %+v, want the other hold kept and told", held)
	}
}
