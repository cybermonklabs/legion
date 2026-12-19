package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// headFour is a fourth head of the pull request of these tests, after headThree.
const headFour = "4444444444444444444444444444444444444444"

// approvedInMerging is LEGION-208 in merging at conflictHead, its merger asked to merge the base
// forward (mergerAskedInMerging), and its reviewer's approval yes: review 11 approved conflictHead.
func approvedInMerging(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := mergerAskedInMerging(t, "")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer),
		Entry: 1, Decision: &record.ReviewDecision{State: "approved", Head: conflictHead, ReviewID: 11}})
	return pool
}

// answers is Dispatch's answer to read: that every commit of the move only merges the base forward
// where only, and that it does more otherwise.
func answers(read record.ForwardMergeRead, only bool) intake.ForwardMergeComputed {
	return intake.ForwardMergeComputed{Issue: "LEGION-208", Read: read, Answer: dispatch.ForwardMergeAnswer{Read: true,
		Base: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", From: read.From, To: read.Head,
		ForwardMergeOnly: only, BaseMergesOnly: only, ConflictMerges: []string{}}}
}

// Legion reads no earlier approval (spec v117 R13): the comparison of a move starts from the head
// before it, never from the head the approval was given at, and only while a comparison is still on
// its way does the next one start where that one started, so one answer judges both moves.
func TestAComparisonStartsFromTheHeadBeforeTheMoveNotFromTheApprovedHead(t *testing.T) {
	t.Parallel()
	pool := approvedInMerging(t)
	pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
	first := recordedPR(t, pool, "LEGION-208").ForwardRead.ForwardMergeRead
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), answers(first, true))

	pushedInMerging(t, pool, 5*time.Minute, forwardHead, headThree)
	if read := recordedPR(t, pool, "LEGION-208").ForwardRead; read == nil || read.From != forwardHead || read.Head != headThree {
		t.Fatalf("after the second move the comparison is %+v, want one from the head before it, %s, to %s", read, forwardHead, headThree)
	}
	pushedInMerging(t, pool, 6*time.Minute, headThree, headFour)
	if read := recordedPR(t, pool, "LEGION-208").ForwardRead; read == nil || read.From != forwardHead || read.Head != headFour {
		t.Fatalf("after a move while a comparison is on its way the comparison is %+v, want one from that one's start, %s, to %s",
			read, forwardHead, headFour)
	}
}

// An approval given of a head the pull request has left is no approval: the review read code the
// branch no longer holds, and Legion reads no earlier approval to carry it to the head (spec v117
// R13). It is recorded as no, and no comparison is queued for it.
func TestAPersonsApprovalOfAnEarlierHeadIsNo(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), waitingOnTheMergeState())
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	mark := lastOutboxID(t, pool)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 21,
		State: "approved", CommitID: conflictHead, HeadSHA: forwardHead, Author: "octocat", AuthorCanWrite: true, Body: "ship it"})

	if decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision; decision == nil || decision.State != "approved" || approving(decision) {
		t.Fatalf("a person's approval of %s at head %s is %+v, want it recorded as no", conflictHead, forwardHead, decision)
	}
	for _, payload := range payloadsSince(t, pool, mark) {
		if read, ok := payload.(record.ForwardMergeRead); ok {
			t.Fatalf("the approval of an earlier head queued the comparison %+v, want none", read)
		}
	}
}

// An approval that is no stays no: a later move of the head brings nothing back, and since no
// approval waits on it, no comparison is queued for it.
func TestAnApprovalThatIsNoQueuesNoComparisonOfALaterMove(t *testing.T) {
	t.Parallel()
	pool := approvedInMerging(t)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 11,
		State: "dismissed", CommitID: conflictHead, HeadSHA: conflictHead, Author: testReviewApp, Body: reviewBody("ship it", conflictHead)})
	if decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision; approving(decision) {
		t.Fatalf("after the dismissal the approval is %+v, want no", decision)
	}
	mark := lastOutboxID(t, pool)
	pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
	for _, payload := range payloadsSince(t, pool, mark) {
		if read, ok := payload.(record.ForwardMergeRead); ok {
			t.Fatalf("a move after the approval became no queued the comparison %+v, want none", read)
		}
	}
	if decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision; approving(decision) {
		t.Fatalf("after the move the approval is %+v, want it still no", decision)
	}
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after the move the task is in %s, want merging: a dismissal changes no work", got)
	}
}
