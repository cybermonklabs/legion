package workflow

import (
	"reflect"
	"testing"
)

func TestADismissalAtTheMergeWithoutARoundChangesNothing(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{false, true} {
		name := "own pull request"
		if linked {
			name = "linked pull request"
		}
		t.Run(name, func(t *testing.T) {
			start := abAtMerge(abYes("h2"))
			review := abPerson(21, ReviewDismissed, "h2")
			if linked {
				start.Linked = []PullRequest{{Repo: "o/lib", Number: 8, Head: "h2", State: PullRequestOpen,
					Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Review: 21}}}
				review.Repo, review.Number = "o/lib", 8
			}
			assertReviewChangesNothing(t, start, review)
		})
	}
}

func TestARequestForChangesAtTheMergeWithoutARoundChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pr   PullRequest
	}{
		{name: "stored approval", pr: abYes("h2")},
		{name: "no stored approval", pr: abGitHub("h2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := abAtMerge(tc.pr)
			assertReviewChangesNothing(t, start, abPerson(22, DecisionChangesRequested, "h2"))
		})
	}
}

func assertReviewChangesNothing(t *testing.T, start State, review Review) {
	t.Helper()
	before := clone(start)
	got, effects := Step(start, abReview(start, review))
	if !reflect.DeepEqual(got, before) || len(effects) != 0 {
		t.Fatalf("%s changed the state or emitted effects outside a review round: task at %d, approval %+v, review seen %d, effects %v",
			review.State, got.Tasks[0].At, got.PullRequest.Approval, got.PullRequest.SeenID, effectKinds(effects))
	}
}
