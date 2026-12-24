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
	var armed, owed, covered time.Time
	defer func() {
		for _, pending := range []supervise.Cancel{timer, retry} {
			if pending != nil {
				pending.Stop()
			}
		}
	}()
	for {
		var due time.Time
		if next := w.flowWake.next(); !next.Equal(armed) {
			if timer != nil {
				if timer.Stop() && !armed.After(clock.Now()) {
					due = armed
				}
				timer = nil
			}
			armed = next
			if !next.IsZero() {
				timer = fireAt(next, next)
			}
		}
		if due.IsZero() {
			select {
			case <-ctx.Done():
				return
			case <-w.flowWake.moved:
				continue
			case due = <-fired:
			}
			if due.Equal(armed) {
				w.flowWake.fired(due)
				armed = time.Time{}
			}
		}
		if !due.After(covered) || due.Before(owed) {
			continue
		}
		owed = due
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
		covered, owed = owed, time.Time{}
	}
}
