package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ApplyTaskSafetyStop holds an independent root on a readable park or label removal whose history is
// not settled. It leaves the root's Dispatch observation as it stands and presents the stop with no
// sequence, which claims no fence: the settled replay of the same event still has its stop to apply.
func (e *Engine) ApplyTaskSafetyStop(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	fact.Observed, fact.StatusMoveSeq = true, 0
	if left, err := e.labelRemoved(ctx, tx, issue, fact); err != nil || left {
		return err
	}
	if !fact.StatusChanged || !record.OutOfWorkflow(fact.Status) || fact.Status == record.DoneStatus {
		return nil
	}
	if fact.Status == issue.Status && !stopNeedsRelease(ctx, issue) {
		return nil
	}
	if taken, err := e.verificationPark(ctx, tx, issue, fact); err != nil || taken {
		if err != nil {
			return err
		}
		updated, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil || updated == nil {
			return err
		}
		updated.Status = issue.Status
		updated.Title, updated.Rank, updated.Priority, updated.Resolved = issue.Title, issue.Rank, issue.Priority, issue.Resolved
		updated.Parent, updated.LastDispatchSeq, updated.HandedOver = issue.Parent, issue.LastDispatchSeq, issue.HandedOver
		updated.DispatchStatus, updated.Ancestry, updated.TodoMoveSeq = issue.DispatchStatus, issue.Ancestry, issue.TodoMoveSeq
		return e.WriteIssue(ctx, tx, *updated)
	}
	if ClosedHere(issue) {
		return nil
	}
	if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
		return err
	}
	return e.leaveHolding(ctx, tx, issue, fact.Status, movedBy(fact), fact.PersonActor != "" || controllerStatusWrite(fact), stopSeq(fact))
}
