package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// tickPeriod is how often the daemon publishes a tick on its worker lane (tickWorkerLane).
const tickPeriod = 5 * time.Minute

// tickWorkerLane queues a tick on the project's worker lane every tickPeriod, for the life of the
// runtime. The state lane publishes only when a state changes, so without a beat of its own a
// reader cannot tell a stopped daemon, or a state lane that no longer publishes, from a quiet
// project; the tick is that beat, and its state sequence says how far the state lane has got.
// A failed queue is logged, and the next tick tries again. A test's workerTicks, when set, is the
// one source of ticks.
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

// queueWorkerTick queues one tick naming the highest state-lane sequence the outbox has published
// for the project (record.Store.PublishedStateSeq), read in the transaction that queues it, and the
// time: a pair true as of that moment. While a tick no run has claimed still waits in the outbox,
// as one does behind a tick the listener refuses, the tick that comes due queues nothing and gives
// the waiting one its sequence and time instead (record.Store.RefreshQueuedTick), so at most one
// such tick waits and the lane holds no backlog of an outage's ticks. The refresh's own count
// decides, so a tick a run claims or finishes meanwhile leaves this one queued, and a due tick is
// never lost. A tick a run has claimed keeps its bytes for every attempt, so a tick retried after
// an outage names its own time and the sequence then, and the tick queued behind it names the
// sequence of the last tick that came due. A daemon whose worker lane is off (no state run) ticks
// nothing.
func (w *workflowRuntime) queueWorkerTick(ctx context.Context) error {
	if w.stateRun == "" {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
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
