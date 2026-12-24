package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const tickPeriod = 5 * time.Minute

const workerEventIDsKept = "7 days"

func (w *workflowRuntime) tickWorkerLane(ctx context.Context) {
	ticks := w.workerTicks
	if ticks == nil {
		ticker := time.NewTicker(tickPeriod)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if err := w.queueWorkerTick(ctx); err != nil {
				w.log.Warn("queue the worker lane's tick failed", "project", w.dispatchProject, "error", err)
			}
		}
	}
}

func (w *workflowRuntime) queueWorkerTick(ctx context.Context) error {
	if w.stateRun == "" {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from worker_event_ids where written_at < now() - $1::interval`, workerEventIDsKept); err != nil {
			return fmt.Errorf("forget the ids of worker events queued before %s: %w", workerEventIDsKept, err)
		}
		seq, err := w.records.PublishedStateSeq(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		queued, err := w.records.RefreshQueuedTick(ctx, tx, w.dispatchProject, seq, time.Now())
		if err != nil || queued {
			return err
		}
		return w.queueWorkerEvent(ctx, tx, workerevent.Event{Kind: workerevent.Tick, StateSeq: seq})
	})
}
