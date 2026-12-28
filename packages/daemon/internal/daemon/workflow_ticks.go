package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const firstControllerTick = time.Minute

func (w *workflowRuntime) tickController(ctx context.Context) {
	if w.controllerTicks != nil {
		for {
			select {
			case <-ctx.Done():
				return
			case at := <-w.controllerTicks:
				w.applyControllerTick(ctx, at)
			}
		}
	}
	interval := w.controllerWake
	if interval <= 0 {
		interval = time.Hour
	}
	delay := firstControllerTick
	if w.controllerFirstWake > 0 {
		delay = w.controllerFirstWake
	}
	first := time.NewTimer(min(delay, interval))
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case at := <-first.C:
		w.applyControllerTick(ctx, at)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-ticker.C:
			w.applyControllerTick(ctx, at)
		}
	}
}

const entrySweepInterval = time.Minute

func entrySweepPeriod(override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	return entrySweepInterval
}

func (w *workflowRuntime) tickEntrySweep(ctx context.Context) {
	ticks := w.entrySweepTicks
	if ticks == nil {
		ticker := time.NewTicker(entrySweepPeriod(w.entrySweep))
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		var at time.Time
		select {
		case <-ctx.Done():
			return
		case at = <-ticks:
		case <-w.entryWake:
			at = w.clockNow()
		}
		w.applyEntrySweep(ctx, at)
		if err := w.queueOwedDesignNews(ctx); err != nil {
			w.log.Warn("queue the reconcile of the news each tree is owed failed", "error", err)
		}
	}
}

func (w *workflowRuntime) applyEntrySweep(ctx context.Context, at time.Time) {
	var candidates []string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		candidates, err = w.admission.EntrySweepCandidates(ctx, tx)
		return err
	}); err != nil {
		w.log.Warn("read the possible retained step entries for the entry sweep failed", "error", err)
	}
	if len(candidates) != 0 {
		ctx = w.admission.ReadTaskAdmission(ctx, candidates)
	}
	owed, err := w.owesEntryWork(ctx)
	if err != nil {
		w.log.Warn("read whether any role is owed the work of its phase entry failed", "error", err)
		return
	}
	if !owed {
		return
	}
	eventID := fmt.Sprintf("entry-sweep:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	if _, err := intake.ApplyFact(ctx, w.pool, "entry-sweep", eventID, intake.EntrySweep{}, w.handlers...); err != nil {
		w.log.Warn("apply the entry sweep failed", "error", err)
	}
}

func (w *workflowRuntime) owesEntryWork(ctx context.Context) (bool, error) {
	var owed bool
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		owed, err = w.admission.OwesEntryWork(ctx, tx)
		return err
	})
	return owed, err
}
