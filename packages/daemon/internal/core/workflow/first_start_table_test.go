package workflow

import "testing"

// firstStartState is the copy's Faults/FirstStartRejoin.lean firstStartCase "ha": on a plan that attests, a
// implements and passed at ha; d needs a, attests it (its one step tests), and stands running before its first
// step (At 0, no wait). With started, d has entered that step (At 1), so its join of a is stale and it reads a
// again.
func firstStartState(started bool) State {
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	test := LineStep{Phase: Testing, Role: Tester, Claim: "t", Attests: true}
	d := Task{ID: "d", State: TaskRunning, Needs: []string{"a"}, AttestationTargets: []string{"a"}, Line: []LineStep{test}}
	runs := []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Entry: 1, Given: true}}
	if started {
		d.At = 1
		runs = append(runs, Run{Task: "d", Place: 1, Role: Tester, Claim: "t", Entry: 1, Given: true})
	}
	return State{
		Issue: "L-13", Generation: 3, Attests: true,
		Tasks: []Task{{ID: "a", At: 1, State: TaskPassed, PassedHead: "ha", Line: []LineStep{impl}}, d},
		Runs:  runs,
		Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: "ia", Commit: "ha", Verdict: VerdictPass,
			Completed: 50}},
		LastEffect: 10,
	}
}

// An attester's first start is a start, not a rejoin (the copy's FirstStartRejoin): a
// settle leaves d, which has not entered its first step, as it stands, Pass 0 and At 0, with no join asked, so its
// first start reads a's head as a start does. The control is the same d once it has entered that step: its join is
// stale, so the settle rejoins it (wait join, Pass 1), as main's stale-join rejoin does.
//
// The fault it catches is the rejoin taking a task before its first step (settleAttestations without t.At != 0),
// which moves a start that never ran back and counts a pass for it.
func TestTheSettleRejoinsNoAttesterBeforeItsFirstStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		started  bool
		wantWait string
		wantPass int64
		wantJoin bool
	}{
		{name: "before its first step", started: false, wantWait: "", wantPass: 0, wantJoin: false},
		{name: "control: after its first step", started: true, wantWait: WaitJoin, wantPass: 1, wantJoin: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			after, effects := Step(firstStartState(tc.started), NewSettle(100))
			d, ok := taskOf(after.Tasks, "d")
			if !ok {
				t.Fatal("d is gone after the settle")
			}
			joined := false
			for _, e := range effects {
				if e.Kind == EffectJoin && e.Join.Task == "d" {
					joined = true
				}
			}
			if d.Wait != tc.wantWait || d.Pass != tc.wantPass || joined != tc.wantJoin {
				t.Fatalf("after the settle d waits %q with Pass %d, joined %t; want %q, Pass %d, joined %t",
					d.Wait, d.Pass, joined, tc.wantWait, tc.wantPass, tc.wantJoin)
			}
		})
	}
}
