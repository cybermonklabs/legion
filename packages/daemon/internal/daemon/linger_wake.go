package daemon

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

type lingerWake struct {
	mu       sync.Mutex
	pass     uint64
	deadline time.Time
	moved    chan struct{}
}

func newLingerWake() *lingerWake {
	return &lingerWake{moved: make(chan struct{}, 1)}
}

func (l *lingerWake) arm(pass uint64, deadline time.Time) {
	l.mu.Lock()
	if pass < l.pass {
		l.mu.Unlock()
		return
	}
	l.pass, l.deadline = pass, deadline
	l.mu.Unlock()
	select {
	case l.moved <- struct{}{}:
	default:
	}
}

func (l *lingerWake) next() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.deadline
}

func (l *lingerWake) fired(deadline time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deadline.Equal(deadline) {
		l.deadline = time.Time{}
	}
}

func (w *workflowRuntime) wakeAtLingerDeadlines(ctx context.Context) {
	if w.lingerWake == nil {
		return
	}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var armed time.Time
	for {
		if next := w.lingerWake.next(); !next.Equal(armed) {
			armed = next
			timer.Stop()
			if !armed.IsZero() {
				timer.Reset(time.Until(armed))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-w.lingerWake.moved:
		case at := <-timer.C:
			w.lingerWake.fired(armed)
			armed = time.Time{}
			w.applyLingerDeadline(ctx, at)
		}
	}
}

func (w *workflowRuntime) applyLingerDeadline(ctx context.Context, at time.Time) {
	eventID := fmt.Sprintf("linger-deadline:%s:%s:%d", w.dispatchProject, w.bootID, at.UnixNano())
	if _, err := intake.ApplyFact(ctx, w.pool, "linger-deadline", eventID, intake.LingerDeadline{}, w.handlers...); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("apply the admission pass at a linger deadline failed", "error", err)
		}
	}
}
