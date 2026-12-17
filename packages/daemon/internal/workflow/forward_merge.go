package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// oweMoveRead records, after a synchronize or reopen that moved pr's head from before, that the
// move is owed a judgement (record.MoveRead) where something waits on it (moveReadOwed): the
// merge-state read the move asks for walks the move's commits and judges it
// (classify.ForwardMerge), and a move that is a forward merge of main resets no approval and keeps
// each pass (spec v129 R13, R27). Until it is judged, a yes approval stays yes and its merge, and
// the round that ends on it, wait (classify.ApprovalWaits), and a join holds (settleJoin). It
// follows mergeForwardLanded, whose ask and messages it leaves as they are.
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

// moveReadOwed says whether a move of pr's head is owed a judgement where s's task stands, which
// is wherever a pass or an approval would otherwise go stale: on its own pull request while its
// last pass waits for its attestations (waitsForAttestation) or a step of the join it stands at has
// reported (joinReported); where the task stands at its reviewer's step or after it
// (approvalCarries) and its approval is yes, or no by a reset that changed no work (a dismissal,
// noWithoutChange: a later commit is still judged, the owner's ruling of 2026-12-18); or at the head
// a landed merge forward left (mergedForwardHead), whose judgement decides a completion at the head
// it replaced (replacedCarries). An approval a change of the work set to no waits on nothing.
func (e *Engine) moveReadOwed(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	if _, waits := waitsForAttestation(s); waits && !pr.Linked || mergedForwardHead(pr) || !pr.Linked && joinReported(s) {
		return true, nil
	}
	if !approvalCarries(s) {
		return false, nil
	}
	decision, _, _, err := e.liveApproval(ctx, tx, s, pr)
	return approving(decision) || noWithoutChange(decision), err
}

// joinReported says whether s's task stands at a join one of whose steps has reported, whose
// report a move of the head would otherwise make stale (joinedStep.standsAt).
func joinReported(s TaskScope) bool {
	if !s.walk.joins() || s.plan == nil {
		return false
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return false
	}
	for _, at := range s.walk.joinAt(s.walk.Place) {
		if slices.Contains(task.JoinReported, at) {
			return true
		}
	}
	return false
}

// movesOwed says whether pr owes a move of its head a judgement (record.MoveRead with no Forward).
func movesOwed(pr record.PullRequest) bool {
	return slices.ContainsFunc(pr.MoveReads, func(read record.MoveRead) bool { return read.Forward == nil })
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
// A join that holds the reviewer's step is the review, whichever of its steps the task's place
// names (Walk.joinedPlace).
func approvalCarries(s TaskScope) bool {
	if s.walk.joinedPlace(claim.RoleReviewer) > 0 {
		return true
	}
	review, reviewed := s.walk.placeOfRole(claim.RoleReviewer)
	place, placed := s.walk.placeIn(s.placedAt())
	return reviewed && placed && place.Rank() >= review.Rank()
}

// judgeMoveReads records on pr the merge-state read's judgement of each move it owed one
// (classify.MoveReadsJudged), and says whether any was judged. A move judged no is a reset: an
// approval that is yes, or no by a reset that changed no work, whose walk back to its head runs
// through it is set to no for the change of the work at that moment (resetForMore), and the round,
// the join or the merge is judged again by the caller.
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
	if err != nil || !approving(decision) && !noWithoutChange(decision) {
		return true, err
	}
	if decided, forward := classify.ForwardMergesFrom(*pr, decision.Head); decided && !forward {
		return true, e.resetForMore(ctx, tx, s, pr, resetNotForward(pr.HeadSHA))
	}
	return true, nil
}

// judgeMovesOf records the merge-state read's judgement of each move pr owed one
// (judgeMoveReads), whatever head the read answered for, and judges the round or the approval
// again where any was judged (reaskRoundSince, against the reviewer row as it stood before a reset
// the judgement made): a judgement can release the merge, end the round's wait, or reset the
// approval, which leaves the round stuck and tells the architect once. A join the task stands at
// is judged again too (settleJoin), as it held while the move was owed.
func (e *Engine) judgeMovesOf(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, fact intake.PullRequestMergeability) error {
	if len(fact.Moves) == 0 {
		return nil
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	prior := *pr
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	judged, err := e.judgeMoveReads(ctx, tx, s, pr, fact)
	if err != nil || !judged {
		return err
	}
	if err := e.reaskRoundSince(ctx, tx, s, pr, prior, &reviewer, byForwardMerge); err != nil {
		return err
	}
	if pr.Linked {
		return nil
	}
	now, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok || !now.walk.joins() {
		return err
	}
	return e.settleJoin(ctx, tx, now, pr)
}
