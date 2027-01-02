package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) closeRoot(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	if err := e.store.DropStatusWrites(ctx, tx, root.Key); err != nil {
		return intake.Result{}, err
	}
	if root.DispatchStatus == record.DoneStatus {
		return intake.Result{}, e.leave(ctx, tx, *root, record.DoneStatus, "its architect (close_root), with Dispatch showing it done")
	}
	e.logOnCommit(ctx, "workflow: its architect asks Dispatch to close the issue; the daemon leaves the workflow when Dispatch closes it",
		"issue", root.Key, "phase", root.Phase, "status", root.DispatchStatus)
	return intake.Result{}, e.enqueue(ctx, tx, root.Key, record.CloseRequest(root.DispatchStatus, fact.Message(), root.Generation))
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
