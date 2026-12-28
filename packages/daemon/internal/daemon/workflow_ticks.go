package daemon

import (
	"context"
	"time"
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

// tickEntrySweep now only queues the reconcile of the news each tree is owed: the boot's reconcile of that news
// replaces it once it ships.
func (w *workflowRuntime) tickEntrySweep(ctx context.Context) {
	ticks := w.entrySweepTicks
	if ticks == nil {
		ticker := time.NewTicker(entrySweepPeriod(w.entrySweep))
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if err := w.queueOwedDesignNews(ctx); err != nil {
				w.log.Warn("queue the reconcile of the news each tree is owed failed", "error", err)
			}
		}
	}
}
