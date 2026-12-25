package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const flowDeadlineRetry = 30 * time.Second

func (w *workflowRuntime) wakeAtFlowDeadlines(ctx context.Context) {
	clock := w.flowClock
	if clock == nil {
		clock = supervise.RealClock{}
	}
	fired := make(chan time.Time, 1)
	fireAt := func(at, deadline time.Time) supervise.Cancel {
		return clock.At(at, func() {
			select {
			case fired <- deadline:
			case <-ctx.Done():
			}
		})
	}
	var timer, retry supervise.Cancel
	var armed, owed time.Time
	defer func() {
		for _, pending := range []supervise.Cancel{timer, retry} {
			if pending != nil {
				pending.Stop()
			}
		}
	}()
	for {
		if next := w.flowWake.next(); !next.Equal(armed) {
			armed = next
			if timer != nil {
				timer.Stop()
				timer = nil
			}
			if !next.IsZero() {
				timer = fireAt(next, next)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.flowWake.moved:
			continue
		case at := <-fired:
			switch {
			case at.Equal(armed) && at.Equal(w.flowWake.next()):
				w.flowWake.fired(at)
				armed, owed = time.Time{}, at
			case !at.Equal(owed):
				continue
			}
		}
		if retry != nil {
			retry.Stop()
			retry = nil
		}
		id := fmt.Sprintf("flow-deadline:%s:%s:%d", w.dispatchProject, w.bootID, owed.UnixNano())
		if _, err := intake.ApplyFact(ctx, w.pool, "flow-deadline", id, intake.FlowDeadline{At: owed}, w.handlers...); err != nil {
			if ctx.Err() != nil {
				return
			}
			again := clock.Now().Add(flowDeadlineRetry)
			w.log.Warn("apply the admission pass at a delivery age-out failed; it is applied again", "deadline", owed, "retry_at", again, "error", err)
			retry = fireAt(again, owed)
			continue
		}
		owed = time.Time{}
	}
}
