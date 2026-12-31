package accesslog

import (
	"context"
	"sync/atomic"
	"time"
)

// SharedWait is the wait for a pooled connection of a read that several requests share. The read
// runs on the context of the request that began it, so only that request's Timing hears of it.
type SharedWait struct {
	outer                    *SharedWait
	began, connected, failed atomic.Int64
}

type sharedWaitKey struct{}

// ShareWait is ctx for a read that other requests may join, and the wait that the read records.
func ShareWait(ctx context.Context) (context.Context, *SharedWait) {
	wait := &SharedWait{outer: SharedWaitOf(ctx)}
	return context.WithValue(ctx, sharedWaitKey{}, wait), wait
}

// SharedWaitOf is the wait of the shared read that runs on ctx, or nil. Every method of a nil
// *SharedWait does nothing.
func SharedWaitOf(ctx context.Context) *SharedWait {
	wait, _ := ctx.Value(sharedWaitKey{}).(*SharedWait)
	return wait
}

// Begin records that the read began to wait for a connection.
func (w *SharedWait) Begin(at time.Time) {
	for ; w != nil; w = w.outer {
		w.began.CompareAndSwap(0, at.UnixNano())
	}
}

// End records that a wait of the read ended, with a connection or without one.
func (w *SharedWait) End(at time.Time, connected bool) {
	for ; w != nil; w = w.outer {
		if connected {
			w.connected.CompareAndSwap(0, at.UnixNano())
		} else {
			w.failed.Store(at.UnixNano())
		}
	}
}

// JoinWait takes the wait of a shared read into the first wait of the request of ctx, which joined
// the read at joined and stopped waiting on it now: the part of the read's wait for a connection
// that the request sat through. The read's connection starts the request.
func JoinWait(ctx context.Context, joined, now time.Time, wait *SharedWait) {
	if wait == nil || wait.began.Load() == 0 {
		return
	}
	from := max(joined.UnixNano(), wait.began.Load())
	until := wait.connected.Load()
	connected := until != 0
	if !connected {
		until = wait.failed.Load()
	}
	if until == 0 {
		until = now.UnixNano()
	}
	began, ended := time.Unix(0, from), time.Unix(0, max(from, until))
	TimingOf(ctx).EndFirstWait(began, ended, connected)
	outer := SharedWaitOf(ctx)
	outer.Begin(began)
	outer.End(ended, connected)
}
