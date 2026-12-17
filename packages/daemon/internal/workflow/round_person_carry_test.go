package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person's approval of H, which stays yes across a move to M judged a forward merge of the base,
// decides the round on the reviewer's completion at M: the reviewer read M, which holds the code the
// person approved and a merge of the base besides. A completion at H decides it too, and a
// completion at a third head the approval does not stand at leaves the round stuck, since the
// reviewer has not read the approved code.
func TestAPersonsCarriedApprovalDecidesTheRoundOnACompletionAtTheHeadItStandsAt(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{State: record.PullRequestOpen, Repo: "sjawhar/legion", Number: 42, HeadSHA: headTwo, Base: "main",
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded,
		MoveReads: []record.MoveRead{judgedRead(headOne, headTwo, true)}}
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
