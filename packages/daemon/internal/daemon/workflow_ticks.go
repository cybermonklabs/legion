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
