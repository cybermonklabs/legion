package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestGitHubMergeStateDoesNotReportAJoinedReviewStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                            string
		at, reviewer, joined, wantPlace int
	}{
		{"tester first", 2, 3, 3, 2},
		{"reviewer first", 2, 2, 3, 2},
		{"serial reviewer", 3, 3, 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			pr := recordedPR(t, pool, key)
			roles := []string{"implementer", "tester", "reviewer", "tester"}
			if tc.reviewer == 2 {
				roles[1], roles[2] = roles[2], roles[1]
			}
			seedStepsAt(t, pool, key, 1, tc.at, nil, roles...)
			if _, err := pool.Exec(t.Context(), `update plan_tasks set branch=$2 where issue=$1 and task='a'`, key, pr.Branch); err != nil {
				t.Fatal(err)
			}
			if tc.joined > 0 {
				if _, err := pool.Exec(t.Context(), `update plan_steps set together=true where issue=$1 and task='a' and position=$2`, key, tc.joined); err != nil {
					t.Fatal(err)
				}
			}
			// A kept completion has a time (#11172), and only a completion moves the task on GitHub's answer:
			// without CompletedAt the serial reviewer's row is no completion, and the joined controls
			// would hold for that reason alone.
			seedPhase(t, pool, record.PhaseRow{Issue: key, StepTask: "a", StepPlace: tc.reviewer,
				Role: claim.RoleReviewer, Claim: reviewClaim, HandoffCommit: pr.HeadSHA, HandoffRecord: "review", HandoffVersion: 1,
				CompletedAt: stepClock, Decision: &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}})
			engine := testEngine(config.DesignGateRootIssues, nil)
			before := tasksOf(t, pool, engine, key)["a"]
			if before.Place != stepPlace(tc.at) || len(before.JoinReported) != 0 {
				t.Fatalf("before GitHub's answer the task is at %v with joined reports %v", before.Place, before.JoinReported)
			}
			mustSpend(t, "GitHub's clean merge-state answer", applyFacts(t, pool, engine)("clean", intake.PullRequestMergeability{
				Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Base: pr.Base,
				MergeState: record.MergeStateClean, Mergeable: record.MergeabilityMergeable}))
			if got := recordedPR(t, pool, key); got.MergeState != record.MergeStateClean {
				t.Fatalf("GitHub's answer did not apply: %+v", got)
			}
			after := tasksOf(t, pool, engine, key)["a"]
			if after.Place != stepPlace(tc.wantPlace) || len(after.JoinReported) != 0 {
				t.Errorf("GitHub's answer left the task at %v with joined reports %v; want place %d and no joined report",
					after.Place, after.JoinReported, tc.wantPlace)
			}
		})
	}
}
