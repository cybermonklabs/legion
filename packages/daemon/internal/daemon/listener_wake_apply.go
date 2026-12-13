package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// listenerWakeApply waits for every lower row of the same claim, whatever its next_at, so a backed
// off report cannot be overtaken by a later one. Its fact uses this row's id, since the source
// report's id was already marked when the report was accepted. The workflow's RetryLater for a
// release that still stands becomes this row's routine wait, so it rolls back the fact's mark and
// never sends the source message back to intake.
func (r *outbox) listenerWakeApply(ctx context.Context, row record.OutboxRow, payload record.ListenerWakeApply) error {
	var earlier bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		earlier, err = r.records.ListenerWakePending(ctx, tx, row.Issue, payload.Claim, row.ID)
		return err
	}); err != nil {
		return fmt.Errorf("read the earlier listener wakes of %s: %w", payload.Claim, err)
	}
	if earlier {
		return routineWaiting{err: wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("the deferred %s wake of %s waits for an earlier accepted wake of its claim", payload.Kind, payload.Claim))}
	}
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("listener-wake:%s:%d", row.Issue, row.ID),
		intake.DeferredListenerWake{Issue: row.Issue, Wake: payload}, r.handlers...)
	var later *intake.RetryLater
	if errors.As(err, &later) {
		return routineWaiting{err: wait.Until(r.now().UTC().Add(later.After), later.Error())}
	}
	if err != nil {
		return fmt.Errorf("apply the deferred %s wake of %s: %w", payload.Kind, payload.Claim, err)
	}
	return nil
}
