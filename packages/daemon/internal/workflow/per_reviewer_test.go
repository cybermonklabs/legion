package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
			// A draft link does not end the round when its first reviewer requests changes.
			linked := seedReviewerVoteLink(t, pool, base.Repo, true, base.SubmittedAt.Add(-time.Hour))
			apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			request := writerReview(base, linked.Number, 100, linkedOldHead, 0)
			request.State = "changes_requested"
			approval := writerReview(base, linked.Number, 200, linkedOldHead, time.Minute)
			approval.Author = "another-maintainer"
			events := []intake.PullRequestReview{request, approval, dismissalOf(approval)}
			names := []string{"request changes", "approve", "dismiss approval"}
			for _, idx := range tc.order {
				mustTake(t, names[idx], apply(names[idx], events[idx]))
				if idx == 1 {
					if fact := mustStoreReview(t, pool, approval); fact.Dismissed != (tc.order[0] == 2) || !fact.CanWrite {
						t.Fatalf("runner-up approval = %+v, want write access and dismissal only in the dismissal-first order", fact)
					}
				}
			}
			got := decisionWords(storedPullRequest(t, pool, linked.Repo, linked.Number).ReviewDecision)
			if want := "changes_requested/100@" + linkedOldHead; got != want {
				t.Errorf("linked pull request's decision = %s, want %s", got, want)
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

func TestAnOldSharedReviewFenceDoesNotOwnAnotherAuthorsRequest(t *testing.T) {
	t.Parallel()
	for _, copied := range []bool{false, true} {
		name := "direct approval"
		if copied {
			name = "copied approval"
		}
		t.Run(name, func(t *testing.T) {
			_, _, base, pool := dismissalFixture(t, false, false)
			own := storedPullRequest(t, pool, base.Repo, base.Number)
			at := base.SubmittedAt.Add(time.Minute)
			legacy := &record.ReviewDecision{State: "approved", Head: headOne, Person: true, ReviewID: 200}
			execSQL(t, pool, `update pull_requests set review_applied = 200, review_applied_at = $3, review_applied_head = $4
				where lower(repo) = lower($1) and number = $2`, own.Repo, own.Number, at, headOne)
			if copied {
				source := seedDismissalLink(t, pool, own.Repo)
				execSQL(t, pool, `update pull_requests set review_seen = 200, review_seen_at = $3,
					review_applied = 200, review_applied_at = $3, review_applied_head = $4,
					review_decision = jsonb_build_object('reviewId', 200, 'state', 'approved', 'person', true, 'head', $4::text)
					where lower(repo) = lower($1) and number = $2`, source.Repo, source.Number, at, headOne)
			} else {
				execSQL(t, pool, `update pull_requests set review_seen = 200, review_seen_at = $3
					where lower(repo) = lower($1) and number = $2`, own.Repo, own.Number, at)
			}
			seedPhase(t, pool, record.PhaseRow{Issue: own.Issue, Role: claim.RoleReviewer, Decision: legacy})
			apply := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			request := writerReview(base, own.Number, 100, headOne, 0)
			request.State = "changes_requested"
			mustTake(t, "the earlier request arrives", apply("earlier-request", request))
			mustStoreReview(t, pool, request)
			if got, want := decisionWords(reviewerDecision(t, pool)), "changes_requested/100@"+headOne; got != want {
				t.Errorf("reviewer's decision = %s, want %s: the shared fence cannot name the author of the request", got, want)
			}
		})
	}
}

func TestApprovalDoesNotClearAnUnattributedChangeRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	root := reviewRoot()
	apply := applyFactsRaw(t, pool, engine)
	// An owner's stop counts votes without settling on the old request.
	mustTake(t, "the owner's stop", apply("stop",
		ownersStop(t, issueOf(t, pool, engine, root.Key), defaultTask)))
	if got := issuePhase(t, pool); got != phase.Held {
		t.Fatalf("setup: issue phase = %s, want held from reviewing", got)
	}
	row := phaseRowOf(t, pool, claim.RoleReviewer)
	row.Decision = &record.ReviewDecision{State: "changes_requested", Head: headOne, ReviewID: 100, Person: true}
	seedPhase(t, pool, row)
	base := intake.PullRequestReview{Repo: root.Repo, Number: 42, State: "approved",
		Author: "maintainer", SubmittedAt: engine.now()}
	approval := writerReview(base, base.Number, 200, headOne, time.Minute)
	approval.Author = "another-maintainer"
	mustTake(t, "approve", apply("approve", approval))
	if got, want := decisionWords(reviewerDecision(t, pool)), "changes_requested/100@"+headOne; got != want {
		t.Errorf("reviewer's decision = %s, want %s", got, want)
	}
	legacy := writerReview(base, base.Number, 100, headOne, 0)
	mustTake(t, "dismiss the legacy request", apply("dismiss-legacy", dismissalOf(legacy)))
	if got, want := decisionWords(reviewerDecision(t, pool)), "approved/200@"+headOne; got != want {
		t.Errorf("reviewer's decision after the exact dismissal = %s, want %s", got, want)
	}
}
