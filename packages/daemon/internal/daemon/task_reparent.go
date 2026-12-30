package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (q *taskIssueQueue) tellNewParentOfRoot(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	w := q.work
	if !hint.ParentChanged || hint.Lifecycle || !snapshot.Open || w.engine == nil || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return err
	}
	shown, err := w.dispatch.IssueRow(ctx, hint.Issue)
	if err != nil || shown.Parent == nil {
		return err
	}
	return store.TransactScoped(ctx, w.pool, "tell the new parent of a root", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return w.engine.TellReparented(ctx, tx, hint.Issue, *shown.Parent)
	})
}
