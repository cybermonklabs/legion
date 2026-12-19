package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// judgedApproval is LEGION-208's pull request as the merge judges it: with its reviewer's decision.
func judgedApproval(t *testing.T, pool *pgxpool.Pool) (record.PullRequest, *record.ReviewDecision) {
	t.Helper()
	pr := recordedPR(t, pool, "LEGION-208")
	decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision
	pr.ReviewDecision = decision
	return pr, decision
}

// An approval is yes or no (spec v117 R13). A move of the head leaves it yes: the merge waits on
// Dispatch's comparison of the move, as it waits on a required check, and no approval is pending.
// An answer that the move only merges the base forward lets the merge go ahead with the approval
// still yes; an answer of more than a merge is a reset, which sets it to no at that moment, and the
// changed work returns the task to testing.
func TestAMoveOfTheHeadLeavesTheApprovalYesAndItsComparisonDecidesTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		only  bool
		phase phase.Phase
	}{
		{name: "an answer that the move only merges the base", only: true, phase: phase.Merging},
		{name: "an answer of more than a merge of the base", only: false, phase: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := approvedInMerging(t)
			pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)

			pr, decision := judgedApproval(t, pool)
			if !classify.Approved(decision) {
				t.Fatalf("after the move the approval is %+v, want yes until the comparison answers", decision)
			}
			if !classify.ApprovalWaits(pr) || classify.ApprovalStands(pr) {
				t.Fatalf("after the move the merge waits %t and the approval stands %t, want the merge held on the comparison",
					classify.ApprovalWaits(pr), classify.ApprovalStands(pr))
			}
			read := pr.ForwardRead
			if read == nil || read.Answer != nil || read.From != conflictHead || read.Head != forwardHead {
				t.Fatalf("after the move the comparison is %+v, want one on its way from %s to %s", read, conflictHead, forwardHead)
			}

			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), answers(read.ForwardMergeRead, tc.only))
			pr, decision = judgedApproval(t, pool)
			if got := classify.Approved(decision); got != tc.only {
				t.Fatalf("after the answer the approval is %+v (yes %t), want yes %t", decision, got, tc.only)
			}
			if got := classify.ApprovalStands(pr); got != tc.only {
				t.Fatalf("after the answer the approval stands %t, want %t", got, tc.only)
			}
			if got := issuePhase(t, pool); got != tc.phase {
				t.Fatalf("after the answer the task is in %s, want %s", got, tc.phase)
			}
		})
	}
}
