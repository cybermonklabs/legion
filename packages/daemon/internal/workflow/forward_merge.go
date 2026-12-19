package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// oweMoveRead records, after a synchronize or reopen that moved pr's head from before, that the
// move is owed a judgement (record.MoveRead) where something waits on it (moveReadOwed): the
// merge-state read the move asks for reads the move's head commit and judges it
// (classify.ForwardMerge), and a move that is a forward merge of the base resets no approval and
// keeps each pass (spec v117 R13). Until it is judged, a yes approval stays yes and its merge, and
// the round that ends on it, wait (classify.ApprovalWaits). It follows mergeForwardLanded, whose ask
// and messages it leaves as they are.
func (e *Engine) oweMoveRead(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, before string) error {
	if pr.State != record.PullRequestOpen || before == "" || before == pr.HeadSHA {
		return nil
	}
	owed, err := e.moveReadOwed(ctx, tx, s, *pr)
	if err != nil || !owed {
		return err
	}
	reads := classify.MoveReadsWith(pr.MoveReads, before, pr.HeadSHA)
	if len(reads) == len(pr.MoveReads) && (len(reads) == 0 || reads[len(reads)-1] == pr.MoveReads[len(pr.MoveReads)-1]) {
		return nil
	}
	pr.MoveReads = reads
	return e.putPullRequest(ctx, tx, *pr)
}

// moveReadOwed says whether a move of pr's head is owed a judgement where s's task stands: on its
// own pull request while its last pass waits for its attestations (waitsForAttestation), where the
// task stands at its reviewer's step or after it (approvalCarries) and its approval is yes, or at
// the head a landed merge forward left (mergedForwardHead), whose judgement decides a completion at
// the head it replaced (replacedCarries). An approval that is no waits on nothing.
func (e *Engine) moveReadOwed(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	if _, waits := waitsForAttestation(s); waits && !pr.Linked || mergedForwardHead(pr) {
		return true, nil
	}
	if !approvalCarries(s) {
		return false, nil
	}
	decision, _, _, err := e.liveApproval(ctx, tx, s, pr)
	return approving(decision), err
}

// waitsForAttestation is s's task where its last own-step pass waits for the attestations of its
// work in a plan of attested tasks: its steps passed (record.TaskPassed), or it holds its merge
// for them (record.StepWaitAttestation). These are the tasks the ancestry read of the head the
// pass stands at serves (outbox's readTaskAttestations).
func waitsForAttestation(s TaskScope) (record.PlanTask, bool) {
	if s.plan == nil || !s.plan.TaskAttestations {
		return record.PlanTask{}, false
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	return task, ok && task.JoinedHead != "" &&
		(task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation)
}

// approvalCarries includes the review and every later place whose merge still needs its approval.
func approvalCarries(s TaskScope) bool {
	review, reviewed := s.walk.placeOfRole(claim.RoleReviewer)
	place, placed := s.walk.placeIn(s.placedAt())
	return reviewed && placed && place.Rank() >= review.Rank()
}

// judgeMoveReads records on pr the merge-state read's judgement of each move it owed one
// (classify.MoveReadsJudged), and says whether any was judged. A move judged no is a reset: a yes
// approval whose walk back to its head runs through it is set to no at that moment (resetForMore),
// and the round or the merge is judged again by the caller.
func (e *Engine) judgeMoveReads(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, fact intake.PullRequestMergeability) (bool, error) {
	reads, changed := classify.MoveReadsJudged(pr.MoveReads, fact.Moves)
	if !changed {
		return false, nil
	}
	pr.MoveReads = reads
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return false, err
	}
	decision, _, _, err := e.liveApproval(ctx, tx, s, *pr)
	if err != nil || !approving(decision) {
		return true, err
	}
	if decided, forward := classify.ForwardMergesFrom(*pr, decision.Head); decided && !forward {
		return true, e.resetForMore(ctx, tx, s, pr, resetNotForward(pr.HeadSHA))
	}
	return true, nil
}

// judgeMovesOf records the merge-state read's judgement of each move pr owed one
// (judgeMoveReads), whatever head the read answered for, and judges the round or the approval
// again where any was judged (reaskRound): a judgement can release the merge, end the round's wait,
// or reset the approval.
func (e *Engine) judgeMovesOf(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, fact intake.PullRequestMergeability) error {
	if len(fact.Moves) == 0 {
		return nil
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	prior := *pr
	judged, err := e.judgeMoveReads(ctx, tx, s, pr, fact)
	if err != nil || !judged {
		return err
	}
	return e.reaskRound(ctx, tx, s, pr, prior, byForwardMerge)
}
