package workflow

import (
	"reflect"
	"slices"
	"testing"
)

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

func TestALinkedGitHubReviewAtAnOldHeadChangesNothing(t *testing.T) {
	t.Parallel()
	start := with(atReviewing("", ""), func(s *State) {
		s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l2", Repo: "acme/lib", Number: 3, SeenAt: 125, SeenID: 20}}
	})
	next, effects := Step(start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: CauseReview,
		Review: Review{Repo: "acme/lib", Number: 3, ID: 21, State: DecisionApproved, Head: "l1", ByApp: true, Claim: cReviewer,
			Entry: 1, Submitted: 150}}))
	if !reflect.DeepEqual(next, start) || len(effects) != 0 {
		t.Fatalf("the linked GitHub review changed the state or emitted effects: linked=%+v, effects=%v", next.Linked, effectKinds(effects))
	}
}

func mergedAtMerge() State {
	return with(abAtMerge(abYes("h2")), func(s *State) {
		s.Tasks[0].PullState = PullRequestMerged
	})
}

func TestAGitHubRejectionOfWorkOnMainChangesNothing(t *testing.T) {
	t.Parallel()
	review := abPerson(31, DecisionChangesRequested, "h2")
	t.Run("no standing round", func(t *testing.T) {
		assertReviewChangesNothing(t, mergedAtMerge(), review)
	})
	t.Run("reviewer rerun still stands", func(t *testing.T) {
		start := abRerunOwed()
		start.Tasks[0].PullState = PullRequestMerged
		assertReviewChangesNothing(t, start, review)
	})
}

func TestAReviewRerunFailureDoesNotReturnWorkOnMain(t *testing.T) {
	t.Parallel()
	fail := reviewerCompletion(VerdictFail)
	fail.Key, fail.Entry = "reviewer-rerun", 2
	for _, onMain := range []bool{false, true} {
		start := with(abRerunOwed(), func(s *State) {
			if onMain {
				s.Tasks[0].PullState = PullRequestMerged
			}
		})
		next, effects := Step(start, NewReport(400, fail))
		task := next.Tasks[0]
		if onMain {
			toldReviewer := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectRoleMessage && e.Message.To == cReviewer && e.Message.Role == Reviewer
			})
			if task.At != 6 || task.State != TaskRunning || len(task.Reruns) != 0 || endsFailed(effects) || !rrEndsAt(effects, 4) || !toldReviewer {
				t.Errorf("failed review of work on main: task=%+v, effects=%v; want a passed review rerun at merge and notice to the reviewer",
					task, effectKinds(effects))
			}
		} else if task.At != 2 || task.State != TaskRunning || !endsFailed(effects) {
			t.Errorf("control: failed review of unmerged work: task=%+v, effects=%v; want return to implementation and a failed run",
				task, effectKinds(effects))
		}
	}
}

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

func TestAWidenedEventOfAPassedTaskOnMainMovesNothing(t *testing.T) {
	t.Parallel()
	start := with(atReviewing("", ""), func(s *State) {
		s.Tasks[0].State, s.Tasks[0].PullState = TaskPassed, PullRequestMerged
		s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
		s.PullRequest.Approval = Approval{Yes: true, Head: "h2"}
	})
	next, effects := Step(start, NewPullRequest(600, PullRequestEvent{Task: "a", PullRequest: start.PullRequest, Cause: "synchronize"}))
	before, task := start.Tasks[0], next.Tasks[0]
	if task.At != before.At || task.State != before.State || task.Pass != before.Pass {
		t.Fatalf("after the widened event the passed task on main is at %d, %s, pass %d, emitting %v; want it as it was: at %d, %s, pass %d",
			task.At, task.State, task.Pass, effectKinds(effects), before.At, before.State, before.Pass)
	}
}
