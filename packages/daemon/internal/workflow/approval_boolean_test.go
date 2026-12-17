package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// headFour is a fourth head of the pull request of these tests, after headThree.
const headFour = "4444444444444444444444444444444444444444"

// baseTip is a commit of main the merges of these tests merge.
const baseTip = "baba000000000000000000000000000000000000"

// approvedInMerging is LEGION-208 in merging at conflictHead, its merger asked to merge the base
// forward (mergerAskedInMerging), and its reviewer's approval yes: review 11 approved conflictHead.
func approvedInMerging(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := mergerAskedInMerging(t, "")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer),
		Entry: 1, Decision: &record.ReviewDecision{State: "approved", Head: conflictHead, ReviewID: 11}})
	return pool
}

// moveJudged is a merge-state read of LEGION-208's pull request #42 that answers only the judgement
// of each move from before to head it names (movesJudgedOn).
func moveJudged(forward bool, moves ...[2]string) intake.PullRequestMergeability {
	return movesJudgedOn("sjawhar/legion", 42, forward, moves...)
}

// movesJudgedOn is a merge-state read of pull request number in repo that answers only the
// judgement of each move from before to head it names (intake.PullRequestMergeability.Moves): it
// names no head, so it records no merge state of its own. A forward move's head commit merges
// baseTip, a commit of main, into the head before it; any other is a plain commit on it.
func movesJudgedOn(repo string, number int, forward bool, moves ...[2]string) intake.PullRequestMergeability {
	fact := intake.PullRequestMergeability{Repo: repo, Number: number}
	for _, move := range moves {
		step := record.MergeStep{SHA: move[1], Parents: []string{move[0]}}
		if forward {
			step.Parents, step.Main = []string{move[0], baseTip}, baseTip
		}
		fact.Moves = append(fact.Moves, record.MoveJudgement{Before: move[0], SHA: move[1], Steps: []record.MergeStep{step}})
	}
	return fact
}

// judgedRead is the move read from before to sha, judged forward or not.
func judgedRead(before, sha string, forward bool) record.MoveRead {
	return record.MoveRead{Before: before, SHA: sha, Forward: &forward}
}

// judgedApproval is LEGION-208's pull request as the merge judges it: with its reviewer's decision.
func judgedApproval(t *testing.T, pool *pgxpool.Pool) (record.PullRequest, *record.ReviewDecision) {
	t.Helper()
	pr := recordedPR(t, pool, "LEGION-208")
	decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision
	pr.ReviewDecision = decision
	return pr, decision
}

// An approval is yes or no (spec v129 R13). A move of the head leaves it yes: the merge waits on the
// merge-state read's judgement of the move, as it waits on a required check, and no approval is
// pending. A move that is a forward merge of main lets the merge go ahead with the approval still
// yes; any other move is a reset, which sets it to no when the judgement arrives, and the changed
// work returns the task to testing.
func TestAMoveOfTheHeadLeavesTheApprovalYesAndItsJudgementDecidesTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		forward bool
		phase   phase.Phase
	}{
		{name: "a merge of the base", forward: true, phase: phase.Merging},
		{name: "a plain commit", forward: false, phase: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := approvedInMerging(t)
			pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)

			pr, decision := judgedApproval(t, pool)
			if !classify.Approved(decision) {
				t.Fatalf("after the move the approval is %+v, want yes until the move is judged", decision)
			}
			if !classify.ApprovalWaits(pr) || classify.ApprovalStands(pr) {
				t.Fatalf("after the move the merge waits %t and the approval stands %t, want the merge held on the judgement",
					classify.ApprovalWaits(pr), classify.ApprovalStands(pr))
			}
			if want := []record.MoveRead{{Before: conflictHead, SHA: forwardHead}}; len(pr.MoveReads) != 1 || pr.MoveReads[0].Before != want[0].Before ||
				pr.MoveReads[0].SHA != want[0].SHA || pr.MoveReads[0].Forward != nil {
				t.Fatalf("after the move the move reads are %+v, want %+v owed", pr.MoveReads, want)
			}

			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), moveJudged(tc.forward, [2]string{conflictHead, forwardHead}))
			pr, decision = judgedApproval(t, pool)
			if got := classify.Approved(decision); got != tc.forward {
				t.Fatalf("after the judgement the approval is %+v (yes %t), want yes %t", decision, got, tc.forward)
			}
			if got := classify.ApprovalStands(pr); got != tc.forward {
				t.Fatalf("after the judgement the approval stands %t, want %t", got, tc.forward)
			}
			if got := issuePhase(t, pool); got != tc.phase {
				t.Fatalf("after the judgement the task is in %s, want %s", got, tc.phase)
			}
		})
	}
}

// One push that adds a plain commit and a merge of the base on top of it is two moves, and the first
// is no forward merge: the approval walks every move since its head (classify.ForwardMergesFrom), so
// a merge on top of new work does not carry it.
func TestAPlainCommitUnderAMergeOfTheBaseResetsTheApproval(t *testing.T) {
	t.Parallel()
	pool := approvedInMerging(t)
	pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
	pushedInMerging(t, pool, 4*time.Minute, forwardHead, headThree)
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), moveJudged(true, [2]string{forwardHead, headThree}))
	if pr, _ := judgedApproval(t, pool); !classify.ApprovalWaits(pr) {
		t.Fatalf("with the first move still owed the merge does not wait: %+v", pr.MoveReads)
	}
	applyRefusingNothing(t, pool, readsAfter(6*time.Minute), moveJudged(false, [2]string{conflictHead, forwardHead}))
	if pr, decision := judgedApproval(t, pool); classify.Approved(decision) || classify.ApprovalStands(pr) {
		t.Fatalf("after a plain commit under a merge of the base the approval is %+v, want no", decision)
	}
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the reset the task is in %s, want testing: the work changed", got)
	}
}

// Legion reads no earlier approval (spec v129 R13): a move is owed its judgement from the head
// before it, never from the head the approval was given at.
func TestAMoveIsJudgedFromTheHeadBeforeItNotFromTheApprovedHead(t *testing.T) {
	t.Parallel()
	pool := approvedInMerging(t)
	pushedInMerging(t, pool, 3*time.Minute, conflictHead, forwardHead)
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), moveJudged(true, [2]string{conflictHead, forwardHead}))
	pushedInMerging(t, pool, 5*time.Minute, forwardHead, headThree)
	reads := recordedPR(t, pool, "LEGION-208").MoveReads
	if len(reads) != 2 || reads[1].Before != forwardHead || reads[1].SHA != headThree || reads[1].Forward != nil {
		t.Fatalf("after the second move the move reads are %+v, want the move from %s to %s owed", reads, forwardHead, headThree)
	}
}

// An approval given of a head the pull request has left is no approval: the review read code the
// branch no longer holds, and Legion reads no earlier approval to carry it to the head (spec v129
// R13). It is recorded as no, and no move is owed for it.
func TestAPersonsApprovalOfAnEarlierHeadIsNo(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), waitingOnTheMergeState())
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 21,
		State: "approved", CommitID: conflictHead, HeadSHA: forwardHead, Author: "octocat", AuthorCanWrite: true, Body: "ship it"})

	if decision := phaseRowOf(t, pool, claim.RoleReviewer).Decision; decision == nil || decision.State != "approved" || approving(decision) {
		t.Fatalf("a person's approval of %s at head %s is %+v, want it recorded as no", conflictHead, forwardHead, decision)
	}
	if reads := recordedPR(t, pool, "LEGION-208").MoveReads; len(reads) != 0 {
		t.Fatalf("the approval of an earlier head owes the moves %+v, want none", reads)
	}
}
