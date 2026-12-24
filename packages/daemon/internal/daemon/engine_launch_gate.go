package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) checkEngineLaunch(ctx context.Context, c supervise.Claim) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil {
			return err
		}
		if !run.Current {
			return fmt.Errorf("%w: %s no longer serves the Dispatch run", supervise.ErrStartLeft, c.Issue)
		}
		return nil
	})
}

func (w *workflowRuntime) checkEngineDelivery(ctx context.Context, c supervise.Claim) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := record.ReadEngineClaimRun(ctx, tx, w.dispatchProject, c)
		if err != nil {
			return err
		}
		if !run.ReceiptCurrent && !enginefault.SkipReceiptEpoch() {
			return fmt.Errorf("%w: %s no longer serves the Dispatch run", supervise.ErrStartLeft, c.Issue)
		}
		return nil
	})
}
