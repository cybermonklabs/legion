package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The engine starts no architect, so no phase start carries news into accepting: the move of an
// owed member into accepting is what queues the reconcile of its tree's news (record.OwedNews over
// the record the move leaves), which sends that member's news to the architect that owns it. The
// control is the same move of a member whose holder took the approved version already, which is
// owed nothing and queues none.
func TestAMoveIntoAcceptingOfAnOwedMemberQueuesTheReconcile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		took int
		want int
	}{
		{name: "a reviewer that took the version before the approved one", took: 3, want: 1},
		{name: "a reviewer that took the approved version", took: 4, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
			seedPhase(t, pool, record.PhaseRow{Issue: gatedRoot, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1",
				HandoffVersion: 1, Summary: "looks right"})
			// The approval below decides the round only as the reviewer's own review: a review of
			// the review App whose footer names the session its claim records (byReviewer).
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: gatedRoot, Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/" + gatedRoot, HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
			seedLegacyNewsApproval(t, pool, gatedRoot, gateDoc, 4)
			seedNewsCitation(t, pool, gatedRoot, gatedRoot)
			seedTold(t, pool, gatedRoot, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: tc.took})
			seedTold(t, pool, gatedRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4})

			applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
				intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne, HeadSHA: headOne,
					Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})

			assertPhase(t, pool, phase.Accepting)
			assertOutboxCount(t, pool, "design_changes", tc.want)
		})
	}
}
