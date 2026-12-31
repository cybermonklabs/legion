package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (q *taskIssueQueue) applyRootParent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	w := q.work
	if !hint.ParentChanged || hint.Lifecycle || !snapshot.Open || w.engine == nil || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return err
	}
	shown, err := w.dispatch.IssueRow(ctx, hint.Issue)
	if err != nil {
		return err
	}
	return w.writeRootParent(ctx, intake.ObservedIssue(shown))
}

func (w *workflowRuntime) recordRootParent(ctx context.Context, listed intake.DispatchIssue) error {
	recorded, err := w.recordOf(ctx, listed.Key)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) || intake.ParentKey(recorded.Parent) == listed.Parent {
		return err
	}
	return w.writeRootParent(ctx, listed)
}

func (w *workflowRuntime) writeRootParent(ctx context.Context, shown intake.DispatchIssue) error {
	return store.TransactScoped(ctx, w.pool, "record the new parent of a root", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		reading := record.DispatchReading{Key: shown.Key, Project: w.dispatchProject, Seq: shown.Seq, Status: record.Carry(shown.Status),
			CancelledCloseSeq: shown.CancelledCloseSeq, Parent: record.Carry(shown.Parent)}
		if err := w.records.PutDispatchIssue(ctx, tx, reading); err != nil {
			return err
		}
		return w.engine.ReparentRoot(ctx, tx, shown.Key, record.ParentOf(shown.Parent))
	})
}
