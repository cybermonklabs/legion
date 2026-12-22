package workflow

import "testing"

func TestStaleTesterRunsWithoutReturningPassedTask(t *testing.T) {
	t.Parallel()
	for _, current := range []bool{false, true} {
		name := "stale"
		seen := "old"
		if current {
			name, seen = "current", "new"
		}
		t.Run(name, func(t *testing.T) {
			state := State{Issue: "LEG-12", Generation: 1, Attests: true,
				Tasks: []Task{{ID: "a", At: 3, State: TaskPassed, PassedHead: "new", JoinedHead: "new",
					PullHead: "new", PullState: PullRequestOpen,
					Line: []LineStep{
						{Phase: Implementing, Role: Implementer, Claim: "first", Implements: true},
						{Phase: Testing, Role: Tester, Claim: "tester", Type: TypeTesting, Attests: true},
						{Phase: Implementing, Role: Implementer, Claim: "last", Implements: true},
					}}},
				Runs: []Run{
					{Task: "a", Place: 2, Role: Tester, Claim: "tester", Entry: 1, Given: true},
					{Task: "a", Place: 3, Role: Implementer, Claim: "last", Entry: 1, Given: true},
				},
				Rows: []Row{{Task: "a", Place: 2, Role: Tester, Claim: "tester", Completed: 1, Commit: seen, Verdict: VerdictPass}},
			}
			got, effects := Step(state, NewSettle(2))
			if a := got.Tasks[0]; a.State != TaskPassed || a.At != 3 || a.Pass != 0 {
				t.Fatalf("task = %s at %d with %d returns; want to keep its last step passed without a return", a.State, a.At, a.Pass)
			}
			var starts []Owe
			for _, effect := range effects {
				if effect.Kind == EffectOweTask {
					starts = append(starts, effect.Owe)
				}
			}
			if current {
				if len(starts) != 0 {
					t.Fatalf("starts for a current pass = %+v, want none", starts)
				}
			} else if len(starts) != 1 || starts[0].Place != 2 || starts[0].Claim != "tester" || starts[0].Entry <= 1 {
				t.Fatalf("starts for a stale pass = %+v, want one new entry for the tester at step 2", starts)
			}
		})
	}
}

func TestAnOrdinaryNeedDoesNotGiveATesterAStaleAttestation(t *testing.T) {
	t.Parallel()
	state := State{Issue: "LEG-12", Generation: 1, Attests: true,
		Tasks: []Task{
			{ID: "prerequisite", At: 1, State: TaskDone, PassedHead: "base", JoinedHead: "base",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "implementer", Implements: true}}},
			{ID: "use", At: 1, State: TaskPassed, Needs: []string{"prerequisite"},
				PassedHead: "current", JoinedHead: "current", PullHead: "current", PullState: PullRequestOpen,
				JoinedInputs: []Input{{Key: "prerequisite", Head: "base"}},
				Line:         []LineStep{{Phase: Testing, Role: Tester, Claim: "tester", Type: TypeTesting, Attests: true}}},
		},
		Rows: []Row{{Task: "use", Place: 1, Role: Tester, Claim: "tester", Completed: 1, Commit: "old", Verdict: VerdictPass}},
		Runs: []Run{{Task: "use", Place: 1, Role: Tester, Claim: "tester", Entry: 1, Given: true}},
	}
	got, effects := Step(state, NewSettle(2))
	for _, e := range effects {
		if e.Kind == EffectOweTask && e.Owe.Task == "use" {
			t.Fatalf("tester with only an ordinary need got a stale attestation run: %+v", e.Owe)
		}
	}
	if reruns := got.Tasks[1].Reruns; len(reruns) > 0 {
		t.Fatalf("tester with only an ordinary need owes reruns %v, want none", reruns)
	}
}

func TestANonAttestingReviewDoesNotHoldAnOpenMerge(t *testing.T) {
	t.Parallel()
	open := PullRequest{Task: "use", Repo: "acme/widgets", Number: 12, State: PullRequestOpen, Head: "old",
		Approval: Approval{Yes: true, Head: "old"}}
	s := State{Issue: "LEG-12", Generation: 1, Attests: true, PullRequest: open,
		Tasks: []Task{
			{ID: "prerequisite", At: 1, State: TaskDone, PassedHead: "base", JoinedHead: "base",
				Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "implementer", Implements: true}}},
			{ID: "use", At: 2, State: TaskRunning, Needs: []string{"prerequisite"},
				PullRepo: "acme/widgets", PullNumber: 12, PullHead: "old", PullState: PullRequestOpen,
				Line: []LineStep{
					{Phase: Reviewing, Role: Reviewer, Claim: "reviewer", Type: TypeReview, Attests: true},
					{Phase: Merging, Role: Merger, Claim: "merger"},
				}},
		},
		Rows: []Row{{Task: "use", Place: 1, Role: Reviewer, Claim: "reviewer", Completed: 1,
			Commit: "old", Verdict: VerdictPass, Decision: ReviewDecision{State: DecisionApproved, Head: "old", Entry: 1}}},
	}
	open.Head = "new"
	got, effects := Step(s, NewPullRequest(2, PullRequestEvent{Task: "use", PullRequest: open, NewWork: true, Cause: byPush}))
	if reruns := got.Tasks[1].Reruns; len(reruns) != 0 {
		t.Fatalf("a review with no named attestation holds the merge for stale steps %v, want none", reruns)
	}
	if got.PullRequest.MergerTold != "merge@new" {
		t.Fatalf("merger status = %q, want to proceed at new without a stale review", got.PullRequest.MergerTold)
	}
	for _, e := range effects {
		if e.Kind == EffectOweTask && e.Owe.Role == Reviewer {
			t.Fatalf("a review with no named attestation was started again: %+v", e.Owe)
		}
	}
}
