package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The review app approved headOne and completed; the task's pull request is now at headTwo on main.
// While Dispatch's read of the pair is asked and not answered, the round waits and tells no one. On
// Dispatch's answer that headTwo only merges main into headOne, the approval counts at headTwo. Any
// other answer, no read, or a person's approval is stuck on an approval of other code as before.
func TestAnApprovalOfAnEarlierHeadWaitsForDispatchAndCountsOnItsYes(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	carries := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: headOne, To: headTwo, BaseMergesOnly: &yes, ConflictMerges: []string{}}
	other := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: headOne, To: headTwo, BaseMergesOnly: &no, ConflictMerges: []string{}}
	unread := dispatch.ForwardMergeAnswer{From: headOne, To: headTwo, Reason: "the worker failed"}
	read := func(answer *dispatch.ForwardMergeAnswer) *record.ForwardRead {
		return &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "read-1", Task: "a", Repo: "sjawhar/legion", Number: 42,
			BaseBranch: "main", From: headOne, Head: headTwo, Carry: true}, Answer: answer}
	}
	for _, tc := range []struct {
		name    string
		read    *record.ForwardRead
		person  bool
		outcome roundOutcome
	}{
		{name: "a read of the pair asked and not answered: the round waits", read: read(nil), outcome: roundOpen},
		{name: "Dispatch answered that headTwo only merges main into headOne: the approval counts", read: read(&carries), outcome: roundApproved},
		{name: "Dispatch answered that headTwo adds other commits", read: read(&other), outcome: roundStuck},
		{name: "Dispatch could not read the pair", read: read(&unread), outcome: roundStuck},
		{name: "control: no read", outcome: roundStuck},
		{name: "a person's approval with a read asked and not answered", read: read(nil), person: true, outcome: roundStuck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			engine := testEngine(config.DesignGateRootIssues, nil)
			row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headTwo,
				Decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: tc.person}}
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "sjawhar/legion", Number: 42,
				Base: "main", HeadSHA: headTwo, MergeState: record.MergeStateClean, ForwardRead: tc.read}
			r := engine.pullRound(phase.Reviewing, row, &pr, true)
			if r.outcome != tc.outcome {
				t.Fatalf("the round is %+v, want outcome %d", r, tc.outcome)
			}
			if r.outcome == roundStuck && r.cause != stuckApprovedOtherCode {
				t.Fatalf("the round is stuck with cause %d, want it stuck on an approval of other code", r.cause)
			}
		})
	}
}
