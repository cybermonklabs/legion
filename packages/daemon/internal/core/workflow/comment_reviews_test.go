package workflow

import "testing"

// Under review_on_github comment (PullRequest.CommentReviews) no review of the review App decides a
// round, the reviewer's own included: the reviewer's verdict at its completion decides it. The
// reviewer's own App approval of the head at its review therefore sets no approval and no decision
// on its row. Its control is the same review without CommentReviews, which approves the head; and a
// writer's approval still decides under CommentReviews.
func TestUnderCommentReviewsNoReviewOfTheAppDecides(t *testing.T) {
	t.Parallel()
	writer := abPerson(23, DecisionApproved, "h2")
	for _, c := range []struct {
		name     string
		comment  bool
		review   Review
		approves bool
	}{
		{name: "the reviewer's own App approval under comment reviews", comment: true, review: abAppApproves(21, "h2", 1)},
		{name: "control: the same approval without comment reviews", review: abAppApproves(21, "h2", 1), approves: true},
		{name: "control: a writer's approval under comment reviews", comment: true, review: writer, approves: true},
	} {
		start := reviewing(ReviewDecision{}, pull(func(pr *PullRequest) {
			pr.Base, pr.CommentReviews = abBase, c.comment
		}))
		got, effects := Step(start, abReview(start, c.review))
		row := rowAt(got.Rows, "a", 4, Reviewer)
		if got.PullRequest.Approval.Yes != c.approves || (row.Decision.State == DecisionApproved) != c.approves {
			t.Errorf("%s: approval yes %v, the reviewer's row decided %q; want the approval %v and a decision %v: %v",
				c.name, got.PullRequest.Approval.Yes, row.Decision.State, c.approves, c.approves, effectKinds(effects))
		}
	}
}
