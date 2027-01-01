//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type CiHeldRead struct {
	Entered, Cancelled, release chan struct{}
	enter, cancel               sync.Once
}

func NewCIHeldRead(t *testing.T) *CiHeldRead {
	t.Helper()
	held := &CiHeldRead{Entered: make(chan struct{}), Cancelled: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, func() { close(held.release) })
	return held
}

func (h *CiHeldRead) Wait(r *http.Request) {
	h.enter.Do(func() { close(h.Entered) })
	select {
	case <-r.Context().Done():
		h.cancel.Do(func() { close(h.Cancelled) })
	case <-h.release:
	}
}

type CiReadBounds struct {
	mu    sync.Mutex
	outer *ciEndedBound
	Ended chan struct{}
}

func (b *CiReadBounds) Bound(ctx context.Context) (context.Context, context.CancelFunc) {
	inner := ctx.Value(ciEndedBoundKey{}) != nil
	bound := &ciEndedBound{parent: ctx, done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() { bound.End(ctx.Err()) })
	b.mu.Lock()
	if !inner && b.outer == nil {
		b.outer = bound
	}
	b.mu.Unlock()
	return bound, func() {
		stop()
		bound.End(context.Canceled)
		if inner {
			b.Ended <- struct{}{}
		}
	}
}

func (b *CiReadBounds) Expire(t *testing.T) {
	t.Helper()
	b.mu.Lock()
	outer := b.outer
	b.mu.Unlock()
	if outer == nil {
		t.Fatal("no read of check runs has begun, so no bound is there to end")
	}
	outer.End(context.DeadlineExceeded)
}

type ciEndedBoundKey struct{}

type ciEndedBound struct {
	parent context.Context
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	err    error
}

func (c *ciEndedBound) End(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.err = err
		c.mu.Unlock()
		close(c.done)
	})
}

func (c *ciEndedBound) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *ciEndedBound) Done() <-chan struct{} { return c.done }

func (c *ciEndedBound) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *ciEndedBound) Value(key any) any {
	if key == (ciEndedBoundKey{}) {
		return c
	}
	return c.parent.Value(key)
}
