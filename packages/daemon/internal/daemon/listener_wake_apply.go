package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) collectListenerWakes(ctx context.Context) {
	restored := w.outbox.supervisor.restored
	var held []record.OutboxRow
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-restored:
			for _, row := range held {
				w.applyCollectedListenerWake(ctx, row)
			}
			return
		case <-tick.C:
			var collected []record.OutboxRow
			err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
				collected = nil
				rows, err := tx.Query(ctx, `delete from outbox where project = $1 and kind = $2 returning id, issue, payload`,
					w.dispatchProject, string(record.OutboxKindListenerWakeApply))
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					row := record.OutboxRow{Kind: record.OutboxKindListenerWakeApply}
					if err := rows.Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
						return err
					}
					collected = append(collected, row)
				}
				return rows.Err()
			})
			if err != nil {
				w.log.Warn("listener wake collector: collect accepted wakes", "error", err)
				continue
			}
			held = append(held, collected...)
		}
	}
}

func (w *workflowRuntime) applyCollectedListenerWake(ctx context.Context, row record.OutboxRow) {
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		w.log.Warn("listener wake collector: decode accepted wake", "row", row.ID, "error", err)
		return
	}
	payload, ok := decoded.(record.ListenerWakeApply)
	if !ok {
		return
	}
	for {
		_, err := intake.ApplyFact(ctx, w.pool, "outbox", fmt.Sprintf("listener-wake:%s:%d", row.Issue, row.ID),
			intake.DeferredListenerWake{Issue: row.Issue, Wake: payload}, w.handlers...)
		var later *intake.RetryLater
		if !errors.As(err, &later) {
			if err != nil {
				w.log.Warn("listener wake collector: apply accepted wake", "row", row.ID, "error", err)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(later.After):
		}
	}
}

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
