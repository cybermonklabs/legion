package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) closeRoot(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	if root.DispatchStatus == record.DoneStatus {
		if err := e.store.DropStatusWritesBesideClose(ctx, tx, root.Key); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.leave(ctx, tx, *root, record.DoneStatus, "its architect (close_root), with Dispatch showing it done")
	}
	waiting, err := e.store.LockWaitingClose(ctx, tx, root.Key, root.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.store.DropStatusWrites(ctx, tx, root.Key); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: its architect asks Dispatch to close the issue; the daemon leaves the workflow when Dispatch closes it",
		"issue", root.Key, "phase", root.Phase, "status", root.DispatchStatus)
	request := record.CloseRequest(root.DispatchStatus, fact.Message(), root.Generation)
	if waiting == nil {
		return intake.Result{}, e.enqueue(ctx, tx, root.Key, request)
	}
	row, err := record.NewOutboxRow(root.Key, request, e.now())
	if err != nil {
		return intake.Result{}, err
	}
	row.CreatedAt = waiting.CreatedAt
	_, err = e.store.EnqueueUnder(ctx, tx, waiting.ID, row)
	return intake.Result{}, err
}

func (e *Engine) leaveClosed(ctx context.Context, tx pgx.Tx, issue record.Issue, by string) error {
	if issue.DispatchStatus != record.DoneStatus {
		return nil
	}
	return e.leave(ctx, tx, issue, record.DoneStatus, by)
}

func (e *Engine) CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return nil, err
	}
	return e.requestRefusal(ctx, tx, fact)
}
