package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The review app approved headOne and completed; the task's own pull request is now at headTwo on main.
// While the approval's own read of the pair waits for Dispatch, the round waits, tells no one and does
// not set its report aside. On Dispatch's answer that headTwo only merges main into headOne, the
// approval counts at headTwo. Any other answer, no read, another kind of read, a person's approval or a
// linked pull request's approval is stuck on an approval of other code as before.
func TestAnApprovalOfAnEarlierHeadWaitsForDispatchAndCountsOnItsYes(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	carries := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: headOne, To: headTwo, BaseMergesOnly: &yes, ConflictMerges: []string{}}
	other := dispatch.ForwardMergeAnswer{Read: true, Base: "base-sha", From: headOne, To: headTwo, BaseMergesOnly: &no, ConflictMerges: []string{}}
	unread := dispatch.ForwardMergeAnswer{From: headOne, To: headTwo, Reason: "the worker failed"}
	read := func(id string, carry bool, answer *dispatch.ForwardMergeAnswer) *record.ForwardRead {
		return &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: id, Task: "a", Repo: "sjawhar/legion", Number: 42,
			BaseBranch: "main", From: headOne, Head: headTwo, Carry: carry}, Answer: answer}
	}
	approval := record.ApprovalReadPrefix + "read-1"
	for _, tc := range []struct {
		name     string
		read     *record.ForwardRead
		person   bool
		reviewed string
		linked   bool
		outcome  roundOutcome
	}{
		{name: "the approval's read of the pair asked and not answered: the round waits", read: read(approval, true, nil), outcome: roundOpen},
		{name: "Dispatch answered that headTwo only merges main into headOne: the approval counts", read: read(approval, true, &carries), outcome: roundApproved},
		{name: "Dispatch answered that headTwo adds other commits", read: read(approval, true, &other), outcome: roundStuck},
		{name: "Dispatch could not read the pair", read: read(approval, true, &unread), outcome: roundStuck},
		{name: "control: no read", outcome: roundStuck},
		{name: "an attestation's read of the pair asked and not answered", read: read("read-1", true, nil), outcome: roundStuck},
		{name: "a merging read of the pair asked and not answered", read: read(approval, false, nil), outcome: roundStuck},
		{name: "a person's approval with a read asked and not answered", read: read(approval, true, nil), person: true, outcome: roundStuck},
		{name: "a person's approval of headOne, completed at headOne, with Dispatch's yes", read: read(approval, true, &carries),
			person: true, reviewed: headOne, outcome: roundStuck},
		{name: "a linked pull request's approval with Dispatch's yes", read: read(approval, true, &carries), linked: true, outcome: roundStuck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			engine := testEngine(config.DesignGateRootIssues, nil)
			row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headTwo,
				Decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: tc.person}}
			if tc.reviewed != "" {
				row.HandoffCommit = tc.reviewed
			}
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Task: "a", Repo: "sjawhar/legion", Number: 42,
				Base: "main", HeadSHA: headTwo, MergeState: record.MergeStateClean, ForwardRead: tc.read}
			r := engine.pullRound(phase.Reviewing, row, &pr, !tc.linked)
			if r.outcome != tc.outcome {
				t.Fatalf("the round is %+v, want outcome %d", r, tc.outcome)
			}
			if r.outcome == roundStuck && r.cause != stuckApprovedOtherCode {
				t.Fatalf("the round is stuck with cause %d, want it stuck on an approval of other code", r.cause)
			}
			if r.outcome == roundOpen && r.invalidatesReport() {
				t.Fatalf("the round %+v waits for Dispatch but sets the reviewer's report aside, which restarts a joined review", r)
			}
		})
	}
}

// In a join, the reviewer's step reads at the head where its approval stands: the head it names, or the
// pull request's head where Dispatch's answer carries it there or the round waits for that answer. A
// step read at the approved commit alone would count as stale and start the join again.
func TestAJoinedReviewerStepReadsAtTheHeadItsApprovalStandsAt(t *testing.T) {
	t.Parallel()
	row := record.PhaseRow{Role: claim.RoleReviewer, Decision: &record.ReviewDecision{State: "approved", Head: headOne}}
	if got := (joinedStep{row: row, review: roundApproved, standsAt: headTwo}).head(); got != headTwo {
		t.Errorf("the head of a joined reviewer step whose approval stands at %s = %s, want %s", headTwo, got, headTwo)
	}
	if got := (joinedStep{row: row, review: roundApproved}).head(); got != headOne {
		t.Errorf("control: the head of a joined reviewer step that stands at the head it names = %s, want %s", got, headOne)
	}
}
