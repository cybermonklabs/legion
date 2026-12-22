package workflow

import (
	"slices"
	"testing"
)

// The issue's final move counts only tasks that are done (Main's decision on ReviewSMQuality's
// must-change at 7311b99f, as S5's final hold reads "every task done or cancelled"): a task that
// passed its steps but still waits for its attestation or ancestry check is not done, and closing
// over it would skip that attestation (R24). So neither the take of the last merge nor the
// issue-final decision moves the issue into verifying while such a task stands; the control of
// each is the same state with that task done, which moves it.
func TestAPassedTaskThatWaitsForItsAttestationHoldsTheIssuesFinalMove(t *testing.T) {
	t.Parallel()
	passed := func(state TaskState) Task {
		b := s5Sibling()
		b.State = state
		return b
	}
	for _, sibling := range []TaskState{TaskPassed, TaskDone} {
		moves := sibling == TaskDone
		t.Run("the take of the last merge beside a "+string(sibling)+" sibling", func(t *testing.T) {
			t.Parallel()
			start := s5MergeStanding()
			start.Tasks = append(start.Tasks, passed(sibling))
			next, effects := s5Step(t, start, s5MergeFact(CauseMergeRecheck, start.PullRequest))
			s5RequireTake(t, effects, s5Key7)
			want := TaskDone
			if moves {
				want = TaskVerifying
			}
			if a := taskIn(t, next, "a"); a.State != want {
				t.Fatalf("the take of a's merge beside a %s sibling left a %s, want %s", sibling, a.State, want)
			}
		})
		t.Run("the issue-final decision beside a "+string(sibling)+" sibling", func(t *testing.T) {
			t.Parallel()
			start := s5MergeStanding()
			start.Tasks[0].State, start.Tasks[0].TakenMerge, start.OpenRuns = TaskDone, s5Key7, nil
			start.Tasks = append(start.Tasks, passed(sibling))
			_, effects := s5Step(t, start, NewPullRequest(300, PullRequestEvent{Cause: CauseMergeFinal}))
			if got := slices.Contains(effectKinds(effects), EffectEnterVerifying); got != moves {
				t.Fatalf("the issue-final decision beside a %s sibling entered verifying %t (effects %v), want %t",
					sibling, got, effectKinds(effects), moves)
			}
		})
	}
}

// Once the last task that kept the issue running becomes done, the issue enters verifying in that
// same step, with no other merge: task d took its merge early and is done at its merge step, and
// task a, a checker that implements nothing and needs nothing, passed its steps and is made done by
// the settle (finishAttested), which judges the issue's final move again (issueFinalDecision) and
// moves it over d. The control is a still running at its step, which nothing makes done: the issue
// does not move.
func TestTheLastTaskBecomingDoneMovesTheIssueIntoVerifying(t *testing.T) {
	t.Parallel()
	for _, state := range []TaskState{TaskPassed, TaskRunning} {
		moves := state == TaskPassed
		t.Run("a "+string(state)+" checker beside d's early merge", func(t *testing.T) {
			t.Parallel()
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, MovedAt: 100,
				Tasks: []Task{
					{ID: "a", At: 1, State: state, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester}},
						PassedHead: "a1", JoinedHead: "a1", JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}, ReadComparedKnown: true},
					{ID: "d", At: 2, State: TaskDone, TakenMerge: PullRequestKey{Repo: "o/r", Number: 9},
						Line:      []LineStep{{Phase: Implementing, Role: Implementer, Claim: "impl-d", Implements: true}, {Phase: Merging, Role: Merger, Claim: cMerger}},
						PullState: PullRequestMerged, PullRepo: "o/r", PullNumber: 9},
				}}
			next, effects := Step(s, NewSettle(300))
			if a := taskIn(t, next, "a"); (a.State == TaskDone) != moves {
				t.Fatalf("the settle left a %s, want done %t (the premise)", a.State, moves)
			}
			verifying := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectEnterVerifying && e.Step.Task == "d"
			})
			if verifying != moves {
				t.Fatalf("the settle beside a %s checker entered verifying over d %t (effects %v), want %t", state, verifying, effectKinds(effects), moves)
			}
		})
	}
}
