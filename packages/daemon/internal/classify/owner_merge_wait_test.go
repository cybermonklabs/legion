package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// RoundWaitsOnMergeState reads the claim on the review row it is given. A review under the owner's
// claim (`reviewer:owner`) waits on no merge state. A review under the reviewer's claim, or with
// no claim recorded, does.
func TestNoRoundWaitsOnTheMergeStateAtAReviewStepTheOwnerDoes(t *testing.T) {
	t.Parallel()
	const key, head = "LEGION-208", "h2"
	owner, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken("legion", key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	blocked := &record.PullRequest{Issue: key, Number: 42, HeadSHA: head, State: record.PullRequestOpen, MergeState: record.MergeStateBlocked}
	for _, tc := range []struct {
		name   string
		worker claim.Token
		want   bool
	}{
		{"reviewer:owner", owner, false},
		{"reviewer with no key", reviewer, true},
		{"reviewing with no recorded worker claim", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			approval := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: tc.worker, Decision: &record.ReviewDecision{State: "approved", Head: head}}
			if got := RoundWaitsOnMergeState(phase.Reviewing, approval, blocked); got != tc.want {
				t.Fatalf("%s merge wait = %t, want %t", tc.name, got, tc.want)
			}
		})
	}
}
