package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestGitHubReviewKeepsItsReceiptWithoutAdvancingPositionalWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	anEarlierReviewRead(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const event = "review-source-only"
	fact := intake.PullRequestReview{
		Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		Author: testReviewApp, Body: "Reviewed this exact head.", Submitted: roundSubmitted(t, pool, reviewClaim, headOne),
		SubmittedAt: reviewTestedAt,
	}
	for range 2 {
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", event, fact, engine); err != nil {
			t.Fatalf("retain the GitHub review: %v", err)
		}
	}
	applied, err := intake.Applied(t.Context(), testpg.ForProject(pool), "github", []string{event})
	if err != nil || !applied[event] {
		t.Fatalf("GitHub review receipt = %v, %v, want the original source event retained", applied, err)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("GitHub review advanced the legacy cursor to %s without the task's Dispatch result", got)
	}
}
