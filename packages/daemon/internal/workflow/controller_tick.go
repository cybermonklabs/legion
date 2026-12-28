package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func (e *Engine) controllerTick(ctx context.Context, tx pgx.Tx) (intake.Result, error) {
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.judgeEachOnChecks(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	if err := e.tellEachStanding(ctx, tx, issues); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellEachMergeUnread(ctx, tx)
}
