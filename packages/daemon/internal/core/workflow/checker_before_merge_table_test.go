package workflow

import (
	"slices"
	"testing"
)

func checkerBeforeMergeState(attests bool) State {
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: attests,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "a1", Repo: "o/r", Number: 12, Task: "a"},
		Runs:        []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "LEG-7/impl-a", Entry: 1, Given: true}},
		Tasks: []Task{
			{ID: "a", State: TaskRunning, At: 1, PullState: PullRequestOpen, PullHead: "a1", PullRepo: "o/r", PullNumber: 12,
				Line: []LineStep{takeOwnImplStep("LEG-7/impl-a"), {Phase: Merging, Role: Merger, Claim: cMerger}}},
			{ID: "c", State: TaskRunning, At: 1, Wait: WaitJoin, Needs: []string{"a"},
				Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}},
			{ID: "d", State: TaskRunning, At: 1, Wait: WaitJoin, Needs: []string{"a"},
				Line: []LineStep{{Phase: StepPhase, Role: "custom-check", Claim: "LEG-7/custom-check"}}},
		}}
}

func TestACheckerUsesItsInputsPassedReportBeforeTheMergeWhileAnOrdinaryDependentWaits(t *testing.T) {
	t.Parallel()
	report := Report{Key: "impl-a", Claim: "LEG-7/impl-a", Role: Implementer, Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "a1", Body: "{}", Record: "rec-a", Version: 1, Session: "s-a"}
	for _, tc := range []struct {
		name    string
		attests bool
	}{
		{name: "legacy", attests: false},
		{name: "control: task attestations", attests: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			passed, reported := Step(checkerBeforeMergeState(tc.attests), NewReport(200, report))
			settled, effects := Step(passed, NewSettle(300))
			effects = append(reported, effects...)
			if a := taskIn(t, settled, "a"); a.State != TaskRunning || a.PullState != PullRequestOpen {
				t.Fatalf("after its passing report a is %s with pull request %s; want it running, unmerged", a.State, a.PullState)
			}
			c := taskIn(t, settled, "c")
			if len(startsOf(effects, "c")) != 1 || c.Wait != "" || !slices.Equal(c.JoinedInputs, []Input{{Key: "a", Head: "a1"}}) {
				t.Errorf("before a's merge the checker c started %d times and waits %q joined to %v; want one start joined to a at a1",
					len(startsOf(effects, "c")), c.Wait, c.JoinedInputs)
			}
			if d := taskIn(t, settled, "d"); len(startsOf(effects, "d")) != 0 || d.Wait != WaitJoin {
				t.Errorf("before a's merge the ordinary dependent d started %d times and waits %q; want no start, waiting to join",
					len(startsOf(effects, "d")), d.Wait)
			}
			merged := with(settled, func(s *State) {
				s.PullRequest.State = PullRequestMerged
				s.Tasks[0].State, s.Tasks[0].At, s.Tasks[0].Wait, s.Tasks[0].PullState = TaskDone, 2, "", PullRequestMerged
			})
			after, effects := Step(merged, NewSettle(400))
			if d := taskIn(t, after, "d"); len(startsOf(effects, "d")) != 1 || d.Wait != "" {
				t.Errorf("after a's merge the ordinary dependent d started %d times and waits %q; want one start", len(startsOf(effects, "d")), d.Wait)
			}
		})
	}
}

func TestAPassedHeadRecordedInLegacyReadsCurrentToTheAttestationGate(t *testing.T) {
	t.Parallel()
	implemented := Report{Key: "impl-a", Claim: "LEG-7/impl-a", Role: Implementer, Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "a1", Body: "{}", Record: "rec-a", Version: 1, Session: "s-a"}
	checked := Report{Key: "check-a", Claim: "LEG-7/check-a", Role: "custom-check", Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "a1", Verdict: VerdictPass, Summary: "checked", Session: "s-check"}
	// gate steps a's own check (which ends its last step and meets its merge gate) and a settle, after a's
	// implementation passed with task attestations as given and c's pass at source was carried in with them on.
	gate := func(t *testing.T, attestsFromTheStart bool, source string) Task {
		t.Helper()
		start := with(checkerBeforeMergeState(attestsFromTheStart), func(s *State) {
			s.Tasks = s.Tasks[:2]
			s.Tasks[0].Line = slices.Insert(s.Tasks[0].Line, 1, LineStep{Phase: StepPhase, Role: "custom-check", Claim: "LEG-7/check-a"})
		})
		passed, _ := Step(start, NewReport(200, implemented))
		if a := taskIn(t, passed, "a"); a.PassedHead != "a1" || a.At != 2 {
			t.Errorf("with task attestations %t a's passing implementation left a at %d with passed head %q; want it at its check, passed at a1",
				attestsFromTheStart, a.At, a.PassedHead)
		}
		carried := with(passed, func(s *State) {
			s.Attests = true
			s.Tasks[1].State, s.Tasks[1].Wait, s.Tasks[1].JoinAttempt = TaskPassed, "", 1
			s.Tasks[1].JoinedInputs = []Input{{Key: "a", Head: source}}
			s.Evidence = []Attestation{{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: source, ReadHead: "c1",
				Verdict: VerdictPass, Report: "rec-c"}}
		})
		reported, effects := Step(carried, NewReport(300, checked))
		if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectRefuse }) {
			t.Fatalf("a's check was refused: %+v", effects)
		}
		settled, _ := Step(reported, NewSettle(400))
		return taskIn(t, settled, "a")
	}
	for _, tc := range []struct {
		name     string
		source   string
		proceeds bool
	}{
		{name: "the attester's pass at the passed head recorded in legacy", source: "a1", proceeds: true},
		{name: "control: the attester's pass at another head", source: "a0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			carried, fromTheStart := gate(t, false, tc.source), gate(t, true, tc.source)
			wantAt, wantWait := int64(2), WaitAttestation
			if tc.proceeds {
				wantAt, wantWait = 3, ""
			}
			if carried.At != wantAt || carried.Wait != wantWait {
				t.Errorf("read with task attestations after a legacy pass, c's pass at %s left a at %d waiting %q; want it at %d waiting %q",
					tc.source, carried.At, carried.Wait, wantAt, wantWait)
			}
			if carried.At != fromTheStart.At || carried.Wait != fromTheStart.Wait || carried.State != fromTheStart.State ||
				carried.PassedHead != fromTheStart.PassedHead {
				t.Errorf("after a legacy pass a is %s at %d waiting %q passed at %q; with task attestations from the start %s at %d waiting %q passed at %q",
					carried.State, carried.At, carried.Wait, carried.PassedHead, fromTheStart.State, fromTheStart.At, fromTheStart.Wait, fromTheStart.PassedHead)
			}
		})
	}
}
