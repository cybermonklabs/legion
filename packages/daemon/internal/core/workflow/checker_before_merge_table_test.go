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
