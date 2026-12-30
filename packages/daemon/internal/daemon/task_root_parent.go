package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (q *taskIssueQueue) applyRootParent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if !hint.ParentChanged || hint.Lifecycle || !snapshot.Open || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || recorded.Status == record.DoneStatus || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return err
	}
	if handled, err := q.catchUpIndependentRoot(ctx, snapshot, snapshot.Revision); handled || err != nil {
		return err
	}
	issue, err := w.readTaskIssueFact(ctx, hint, readEvent)
	if err != nil {
		return err
	}
	if issue.Status == record.DoneStatus {
		return nil
	}
	if err := w.catchUpPendingOwnWrite(ctx, issue); err != nil {
		return err
	}
	history, closed, err := q.historyAcrossParentEdit(ctx, issue.Key, issue.Seq)
	if err != nil || closed {
		return err
	}
	issue.TaskRootHistory = history
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), issue, q.lifecycleHandlers...)
	return err
}

func (q *taskIssueQueue) historyAcrossParentEdit(ctx context.Context, key string, through int64) (history *intake.TaskRootHistoryRead, closed bool, err error) {
	recorded, err := q.work.recordOf(ctx, key)
	if err != nil || recorded == nil || !recorded.TaskRootNeedsHistory(through) {
		return nil, false, err
	}
	closed, err = intake.HasUnobservedVerifiedClose(ctx, q.work.dispatch.EventsPage, key, recorded.LastDispatchSeq, through)
	if err != nil || closed {
		return nil, closed, err
	}
	return &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: through}, false, nil
}
