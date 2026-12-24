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
	var timer supervise.Cancel
	var armed time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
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
				timer = clock.At(next, func() {
					select {
					case fired <- next:
					case <-ctx.Done():
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.flowWake.moved:
		case at := <-fired:
			if !at.Equal(armed) || !at.Equal(w.flowWake.next()) {
				continue
			}
			id := fmt.Sprintf("flow-deadline:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
			if _, err := intake.ApplyFact(ctx, w.pool, "flow-deadline", id, intake.FlowDeadline{At: at}, w.handlers...); err != nil {
				if ctx.Err() != nil {
					return
				}
				retry := clock.Now().Add(flowDeadlineRetry)
				w.log.Warn("apply the admission pass at a delivery age-out failed; it is applied again", "deadline", at, "retry_at", retry, "error", err)
				if timer != nil {
					timer.Stop()
				}
				timer = clock.At(retry, func() {
					select {
					case fired <- at:
					case <-ctx.Done():
					}
				})
				continue
			}
			w.flowWake.fired(at)
			armed = time.Time{}
		}
	}
}
