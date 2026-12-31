package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (q *taskIssueQueue) applyRootParent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if !hint.ParentChanged && !hint.Lifecycle || !snapshot.Open || w.engine == nil || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) || hint.Lifecycle && !recorded.Behind(snapshot.Revision) {
		return err
	}
	var shown intake.DispatchIssue
	if hint.ParentChanged {
		shown, err = w.issueAfterEvent(ctx, snapshot, hint, readEvent)
	} else {
		edited, unread := intake.TaskParentChangedAfter(ctx, w.dispatch.EventsPage, hint.Issue, max(hint.Revision, recorded.LastDispatchSeq), snapshot.Revision)
		if unread != nil || !edited {
			return unread
		}
		shown, err = w.issueShownAt(ctx, snapshot)
	}
	if err != nil {
		return err
	}
	return w.writeRootParent(ctx, *recorded, shown)
}

func (w *workflowRuntime) recordRootParent(ctx context.Context, listed intake.DispatchIssue) error {
	recorded, err := w.recordOf(ctx, listed.Key)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) || intake.ParentKey(recorded.Parent) == listed.Parent {
		return err
	}
	return w.writeRootParent(ctx, *recorded, listed)
}

func (w *workflowRuntime) writeRootParent(ctx context.Context, recorded record.Issue, shown intake.DispatchIssue) error {
	shown.Ancestry = nil
	if shown.QueuesUnderParent(&recorded) {
		chain, err := w.chainOf(ctx, ancestry{}, shown.Key, shown.Parent)
		if err != nil {
			return err
		}
		shown.Ancestry = chain
	}
	return store.TransactScoped(ctx, w.pool, "record the new parent of a root", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := blockers.PutParent(ctx, tx, w.records, w.dispatchProject, shown)
		if err != nil {
			return err
		}
		if held != shown.Parent {
			shown.Parent, shown.Ancestry = held, nil
			if held == intake.ParentKey(recorded.Parent) {
				shown.Ancestry = recorded.Ancestry
			}
		}
		return w.engine.ReparentRoot(ctx, tx, shown)
	})
}
