package intake

import (
	"context"
	"sync"
	"testing"
	"time"
)

const maxTimerWindow = 2_147_483 * time.Second

func TestTheIntakeHandlerLimitCoversTheReadsItsWindowBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		window  time.Duration
		limit   time.Duration
		derived bool
	}{
		{"the daemon's default worker_rpc_timeout_seconds", 5 * time.Second, defaultHandlerLimit, false},
		{"the widest window any caller in this tree passes today", 30 * time.Second, defaultHandlerLimit, false},
		{"the last window the floor covers", 200 * time.Second, defaultHandlerLimit, false},
		{"a window just above the floor", 300 * time.Second, 900 * time.Second, true},
		{"a window of a quarter of an hour", 15 * time.Minute, 45 * time.Minute, true},
		{"the largest window a legion.yaml may carry", maxTimerWindow, 3 * maxTimerWindow, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			limit, derived := HandlerLimitFor(row.window)
			if limit != row.limit || derived != row.derived {
				t.Fatalf("HandlerLimitFor(%s) = %s, %t; want %s, %t", row.window, limit, derived, row.limit, row.derived)
			}
			reads := boundedReadsPerFact * row.window
			if limit < reads {
				t.Errorf("a window of %s derives a limit of %s, which is less than the %d bounded reads of %s it has to hold (%s)",
					row.window, limit, boundedReadsPerFact, row.window, reads)
			}
			if limit-reads < row.window {
				t.Errorf("a window of %s derives a limit of %s, which leaves %s above its bounded reads, less than the one whole window the unbounded part is owed",
					row.window, limit, limit-reads)
			}
			if limit < defaultHandlerLimit {
				t.Errorf("a window of %s derives a limit of %s, below the floor of %s", row.window, limit, defaultHandlerLimit)
			}
		})
	}

	withWindow := func(ackWait, handlerLimit time.Duration) ConsumerSpec {
		spec := consumerSpec(&lockedBuffer{})
		spec.AckWait, spec.HandlerLimit = ackWait, handlerLimit
		return spec
	}
	for _, row := range []struct {
		name string
		spec ConsumerSpec
		want time.Duration
	}{
		{"a window above the floor derives the limit the daemon runs under", withWindow(300*time.Second, 0), 900 * time.Second},
		{"a window the floor covers leaves the floor in place", withWindow(5*time.Second, 0), defaultHandlerLimit},
		{"a caller that sets a limit keeps exactly what it set", withWindow(300*time.Second, 600*time.Millisecond), 600 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			normalized, err := normalizedSpec(row.spec)
			if err != nil {
				t.Fatalf("normalizedSpec: %v", err)
			}
			if normalized.HandlerLimit != row.want {
				t.Errorf("a spec with AckWait %s and HandlerLimit %s normalizes to a handler limit of %s, want %s",
					row.spec.AckWait, row.spec.HandlerLimit, normalized.HandlerLimit, row.want)
			}
		})
	}
}

type recordedDeadline struct {
	mu          sync.Mutex
	called      bool
	hasDeadline bool
	remaining   time.Duration
}

func (r *recordedDeadline) record(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.called = true
	deadline, ok := ctx.Deadline()
	r.hasDeadline = ok
	if ok {
		r.remaining = time.Until(deadline)
	}
}

func (r *recordedDeadline) read() (called, hasDeadline bool, remaining time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.called, r.hasDeadline, r.remaining
}
