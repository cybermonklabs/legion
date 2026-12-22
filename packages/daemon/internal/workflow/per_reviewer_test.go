package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnotherReviewerCannotClearChangeRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order []int
	}{
		{"request before approval", []int{0, 1}},
		{"approval before request", []int{1, 0}},
		{"dismiss approval after both reviews", []int{0, 1, 2}},
		{"dismissal before either review arrives", []int{2, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, base, pool := dismissalFixture(t, false, false)
			apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			request := writerReview(base, base.Number, 100, headOne, 0)
			request.State = "changes_requested"
			approval := writerReview(base, base.Number, 200, headOne, time.Minute)
			approval.Author = "another-maintainer"
			events := []intake.PullRequestReview{request, approval, dismissalOf(approval)}
			names := []string{"request changes", "approve", "dismiss approval"}
			for _, idx := range tc.order {
				mustTake(t, names[idx], apply(names[idx], events[idx]))
			}
			if got, want := decisionWords(reviewerDecision(t, pool)), "changes_requested/100@"+headOne; got != want {
				t.Errorf("reviewer's decision = %s, want %s", got, want)
			}
		})
	}
}

func TestDismissingOneApprovalKeepsAnother(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		dismissalFirst bool
		linked         bool
	}{
		{name: "dismissal after both approvals"},
		{name: "dismissal before either approval arrives", dismissalFirst: true},
		{name: "dismiss approval copied from a linked pull request", linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, base, pool := dismissalFixture(t, false, false)
			apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			kept := writerReview(base, base.Number, 100, headOne, 0)
			dismissed := writerReview(base, base.Number, 200, headOne, time.Minute)
			dismissed.Author = "another-maintainer"
			if tc.linked {
				dismissed.Number = seedDismissalLink(t, pool, base.Repo).Number
			}
			if tc.dismissalFirst {
				mustTake(t, "dismiss approval", apply("dismiss approval", dismissalOf(dismissed)))
			}
			mustTake(t, "other approval", apply("other approval", dismissed))
			mustTake(t, "kept approval", apply("kept approval", kept))
			if !tc.dismissalFirst {
				mustTake(t, "dismiss approval", apply("dismiss approval", dismissalOf(dismissed)))
			}
			if got, want := decisionWords(reviewerDecision(t, pool)), "approved/100@"+headOne; got != want {
				t.Errorf("reviewer's decision = %s, want %s", got, want)
			}
			if tc.linked {
				linked := storedPullRequest(t, pool, base.Repo, dismissed.Number)
				if got, want := decisionWords(linked.ReviewDecision), "approved/100@"+headOne; got != want {
					t.Errorf("linked pull request's decision = %s, want %s", got, want)
				}
			}
		})
	}
}

func TestApprovalsOnDifferentHeadsStayIndependent(t *testing.T) {
	t.Parallel()
	_, push, base, pool := dismissalFixture(t, false, false)
	apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
	current := writerReview(base, base.Number, 100, headOne, 0)
	incoming := writerReview(base, base.Number, 200, headTwo, time.Minute)
	incoming.Author = "another-maintainer"
	mustTake(t, "approve current head", apply("approve current head", current))
	mustTake(t, "approve incoming head", apply("approve incoming head", incoming))
	if got, want := decisionWords(reviewerDecision(t, pool)), "approved/100@"+headOne; got != want {
		t.Errorf("reviewer's decision before push = %s, want %s", got, want)
	}
	push(base.Number, headTwo)
	if got, want := decisionWords(reviewerDecision(t, pool)), "approved/200@"+headTwo; got != want {
		t.Errorf("reviewer's decision after push = %s, want %s", got, want)
	}
}

func TestApprovalDoesNotClearAnUnattributedChangeRequest(t *testing.T) {
	t.Parallel()
	_, _, base, pool := dismissalFixture(t, false, false)
	pr := storedPullRequest(t, pool, base.Repo, base.Number)
	seedPhase(t, pool, record.PhaseRow{Issue: pr.Issue, Role: claim.RoleReviewer,
		Decision: &record.ReviewDecision{State: "changes_requested", Head: headOne, ReviewID: 100, Person: true}})
	apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
	approval := writerReview(base, base.Number, 200, headOne, time.Minute)
	approval.Author = "another-maintainer"
	mustTake(t, "approve", apply("approve", approval))
	if got, want := decisionWords(reviewerDecision(t, pool)), "changes_requested/100@"+headOne; got != want {
		t.Errorf("reviewer's decision = %s, want %s", got, want)
	}
}
