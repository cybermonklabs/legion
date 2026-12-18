package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person's approval of H that a merge of the base carried to M decides the round on the
// reviewer's completion at M: the reviewer read M, which holds the code the person approved and
// only merges of the base besides. A completion at H decides it too, and a completion at a third
// head the approval does not stand at leaves the round stuck, since the reviewer has not read the
// approved code.
func TestAPersonsCarriedApprovalDecidesTheRoundOnACompletionAtTheHeadItStandsAt(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{State: record.PullRequestOpen, Repo: "sjawhar/legion", Number: 42, HeadSHA: headTwo, Base: "main",
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded,
		ForwardRead: &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{From: headOne, Head: headTwo, BaseBranch: "main"},
			Answer: &dispatch.ForwardMergeAnswer{Read: true, From: headOne, To: headTwo, ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{}}}}
	for _, tc := range []struct {
		completedAt string
		stuck       bool
	}{
		{completedAt: headOne},
		{completedAt: headTwo},
		{completedAt: headThree, stuck: true},
	} {
		row := record.PhaseRow{Issue: "LEGION-208", Role: "reviewer", Summary: "reviewed", HandoffRecord: "review-1", HandoffVersion: 1,
			HandoffCommit: tc.completedAt, CompletedAt: stepClock, Decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: true}}
		if !row.Completed() {
			t.Fatalf("the reviewer row %+v is not completed", row)
		}
		round := mergingEngine().pullRound(phase.Reviewing, row, &pr, true)
		if stuck := round.outcome == roundStuck; stuck != tc.stuck {
			t.Errorf("a person's approval of %s carried to %s, the reviewer completed at %s: round %+v, want stuck %t",
				headOne, headTwo, tc.completedAt, round, tc.stuck)
		}
	}
}
