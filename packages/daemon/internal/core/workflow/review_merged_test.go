package workflow

import (
	"slices"
	"testing"
)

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

func TestARequestForChangesAtTheMergeOnWorkOnMainSendsNothingBack(t *testing.T) {
	t.Parallel()
	review := abPerson(31, DecisionChangesRequested, "h2")
	t.Run("no standing round", func(t *testing.T) {
		assertReviewChangesNothing(t, mergedAtMerge(), review)
	})
	t.Run("reviewer rerun still stands", func(t *testing.T) {
		start := abRerunOwed()
		start.Tasks[0].PullState = PullRequestMerged
		next, effects := Step(start, abReview(start, review))
		task := next.Tasks[0]
		if task.At != 6 || task.State != TaskRunning || endsFailed(effects) {
			t.Fatalf("after a request for changes on merged work the task is at %d, %s, emitting %v; want it running at its merge (6) and no step ended failed",
				task.At, task.State, effectKinds(effects))
		}
		if !slices.Contains(effectKinds(effects), EffectTell) {
			t.Fatalf("the standing rerun's rejection emitted %v, want a notice that the failure is on main", effectKinds(effects))
		}
	})
}

// A failing tester rerun on merged work passes its run without returning work that's on main.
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
