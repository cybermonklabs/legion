package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReviewRoundRestartsWithoutTellingTheArchitectWhenItsApprovalIsStale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict, decision string
		next              phase.Phase
	}{
		{"pass", "approved", phase.Accepting},
		{"fail", "changes_requested", phase.Implementing},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateUnread)
			root := reviewRoot()
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			first := reviewCompletion(t, pool, root.Key, headOne, "pass")
			mustTake(t, "first reviewer completion", apply("approve", first))
			assertPhase(t, pool, phase.Reviewing)
			if d := reviewerDecision(t, pool); d == nil || d.State != "approved" || d.Head != headOne {
				t.Fatalf("first decision = %+v, want approval at %s", d, headOne)
			}
			branch := claim.IssueBranch(root.Key)
			mustTake(t, "push", apply("push", intake.Push{Repo: root.Repo, Branch: branch, Before: headOne, After: headTwo}))
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("the architect was told before the new head arrived: %+v", told)
			}
			mustTake(t, "synchronize", apply("synchronize", intake.PullRequestSynchronized{Repo: root.Repo, Number: 42, Branch: branch, HeadSHA: headTwo}))
			assertPhase(t, pool, phase.Reviewing)
			if told := reviewStuckNotices(t, pool); len(told) != 0 {
				t.Fatalf("the restarted round sent review-stuck notices %+v, want none", told)
			}
			start := deliverStart(t, pool, root.Key, first.Task, claim.RoleReviewer)
			if start.Entry <= first.Entry {
				t.Fatalf("the queued review start has entry %d, want after %d", start.Entry, first.Entry)
			}
			mustTake(t, "the new head's merge state", apply("clean", intake.PullRequestMergeability{Repo: root.Repo,
				Number: 42, HeadSHA: headTwo, Base: root.DefaultBranch, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
			assertPhase(t, pool, phase.Reviewing)
			second := reviewCompletion(t, pool, root.Key, headTwo, tc.verdict)
			if second.Entry != start.Entry {
				t.Fatalf("report is for entry %d, not the queued review entry %d", second.Entry, start.Entry)
			}
			second.HandoffRecord = "review-2"
			mustTake(t, "fresh reviewer completion", apply("new-verdict", second))
			assertPhase(t, pool, tc.next)
			if d := reviewerDecision(t, pool); d == nil || d.State != tc.decision || d.Head != headTwo || d.Entry != second.Entry {
				t.Fatalf("fresh decision = %+v, want %s at %s from entry %d", d, tc.decision, headTwo, second.Entry)
			}
		})
	}
}
