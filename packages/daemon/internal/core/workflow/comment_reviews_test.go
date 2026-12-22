package workflow

import (
	"reflect"
	"testing"
)

func TestGitHubReviewModeDoesNotChangeCompletionDecision(t *testing.T) {
	t.Parallel()
	for _, comments := range []bool{false, true} {
		start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
			pr.Base, pr.CommentReviews = abBase, comments
		}))
		for _, review := range []Review{abAppApproves(21, "h2", 1), abPerson(23, DecisionApproved, "h2")} {
			got, effects := Step(start, abReview(start, review))
			if !reflect.DeepEqual(got, start) || len(effects) != 0 {
				t.Fatalf("comment reviews=%t: GitHub approval by %s changed the round: %v", comments, review.Author, effectKinds(effects))
			}
		}
		got, effects := Step(start, NewReport(300, reviewerCompletion(VerdictPass)))
		row := rowAt(got.Rows, "a", 4, Reviewer)
		if !got.PullRequest.Approval.Yes || row.Decision.State != DecisionApproved || row.Decision.Head != "h2" || got.Tasks[0].At != 5 {
			t.Errorf("comment reviews=%t: completion at h2 left approval=%+v, decision=%+v, place=%d, effects=%v; want approval at h2 and retro",
				comments, got.PullRequest.Approval, row.Decision, got.Tasks[0].At, effectKinds(effects))
		}
	}
}
