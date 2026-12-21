package workflow

import (
	"slices"
	"testing"
)

// S3's paths after the Lean head 27e3cc70 (CHECK's s3-for-go.md, "A linked review at an old head
// keeps the marks it consumed", LEGION 22:53Z; "Merged work is never sent back by S3's paths", Main
// 23:5xZ applying LEGION 22:52Z, 07:39Z and 15:32Z). Each case states what the rule leaves, field by
// field, and fails on the code before the change.

// refusalOf is the code and words of the first refusal among effects, "" where none.
func refusalOf(effects []Effect) string {
	for _, e := range effects {
		if e.Kind == EffectRefuse {
			return e.Refuse.Code + ": " + e.Refuse.Words
		}
	}
	return ""
}

func endsFailed(effects []Effect) bool {
	return slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep && e.Step.Result == ResultFailed })
}

// A review App review of a linked pull request, posted for the reviewer's claim at a head the pull
// request has left, is refused at that head on the linked pull request as its consumption left it:
// the newest deciding review it consumed stays marked (R27, "Of two reviews that decide one run, the
// later one decides, in GitHub's order"), so an older review cannot decide after it. The copy's table
// case: Witnesses/LinkedOldHead.keeps_marks.
func TestALinkedReviewAtAnOldHeadKeepsTheMarksItConsumed(t *testing.T) {
	t.Parallel()
	start := with(atReviewing("", ""), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l2", Repo: "acme/lib", Number: 3}}
	})
	next, _ := Step(start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: CauseReview,
		Review: Review{Repo: "acme/lib", Number: 3, ID: 21, State: DecisionApproved, Head: "l1", ByApp: true, Claim: cReviewer,
			Entry: 1, Submitted: 150}}))
	got := next.Linked[0]
	if got.SeenAt != 150 || got.SeenID != 21 || got.Decision.Refused != "it was submitted at l1, not the head l2" {
		t.Fatalf("the linked pull request after the old-head review = seen %d/%d, refused %q; want seen 150/21, refused at l1",
			got.SeenAt, got.SeenID, got.Decision.Refused)
	}
}

// mergedAtMerge is task a at its merge, its own pull request merged to main (onMain), its approval
// reading yes at h2 (abAtMerge).
func mergedAtMerge() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks[0].PullState = PullRequestMerged
	})
}

// A person's request for changes after the round, at the merge, on work already on main sends
// nothing back (S1's merged-never-back over S3; LEGION 22:52Z): the reviewer is told the failure is
// main's, by the prompt main's engine sent at a review (EffectTell), the task stays at its merge,
// and no step ends failed.
func TestARequestForChangesAtTheMergeOnWorkOnMainSendsNothingBack(t *testing.T) {
	t.Parallel()
	start := mergedAtMerge()
	next, effects := Step(start, NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: CauseReview,
		Review: Review{Repo: "o/r", Number: 7, ID: 31, State: DecisionChangesRequested, Head: "h2", Author: "person", CanWrite: true,
			Submitted: 350, Body: "fix it"}}))
	task := next.Tasks[0]
	if task.At != 6 || task.State != TaskRunning || endsFailed(effects) {
		t.Fatalf("after a request for changes on merged work the task is at %d, %s, emitting %v; want it running at its merge (6) and no step ended failed",
			task.At, task.State, effectKinds(effects))
	}
	if !slices.Contains(effectKinds(effects), EffectTell) {
		t.Fatalf("after a request for changes on merged work the effects are %v, want the reviewer told the failure is main's", effectKinds(effects))
	}
}

// A tester that runs again at the merge, on work already on main, and reports a fail passes its run
// (LEGION 15:32Z: "its step passes" at a rerun means that run passes): the run ends passed, the task
// stays at its merge, and the place leaves its reruns.
func TestAFailingRerunAtTheMergeOnWorkOnMainPassesTheRun(t *testing.T) {
	t.Parallel()
	start := with(mergedAtMerge(), func(s *State) {
		s.Tasks[0].Reruns = []int64{3}
		s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
	})
	fail := testerPass()
	fail.Key, fail.Entry, fail.Verdict, fail.Summary = "tester-rerun", 2, VerdictFail, "fails"
	next, effects := Step(start, NewReport(500, fail))
	task := next.Tasks[0]
	passed := slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectEndStep && e.Step.Result == ResultPassed && e.Step.Place == 3
	})
	if task.At != 6 || len(task.Reruns) != 0 || !passed || endsFailed(effects) {
		t.Fatalf("after the failing rerun on merged work the task is at %d with reruns %v, emitting %v (refused %q); want it at its merge (6), no reruns, and the tester's run ended passed",
			task.At, task.Reruns, effectKinds(effects), refusalOf(effects))
	}
}

// A widened pull_request event of a passed task whose own work is on main moves nothing (S1's
// pullRequestEvent, which the widened event follows): the event writes the record, and the task
// keeps its place, its state and its pass.
func TestAWidenedEventOfAPassedTaskOnMainMovesNothing(t *testing.T) {
	t.Parallel()
	start := with(atReviewing(DecisionApproved, "h2"), func(s *State) {
		s.Tasks[0].State, s.Tasks[0].PullState = TaskPassed, PullRequestMerged
		s.Rows[len(s.Rows)-1] = reviewedRow(DecisionApproved, "h2")
	})
	next, effects := Step(start, NewPullRequest(600, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: "synchronize"}))
	before, task := start.Tasks[0], next.Tasks[0]
	if task.At != before.At || task.State != before.State || task.Pass != before.Pass {
		t.Fatalf("after the widened event the passed task on main is at %d, %s, pass %d, emitting %v; want it as it was: at %d, %s, pass %d",
			task.At, task.State, task.Pass, effectKinds(effects), before.At, before.State, before.Pass)
	}
}
