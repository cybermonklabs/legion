package bus

import (
	"context"
	"sync"

	"github.com/nats-io/nats.go"
)

type transportTails struct {
	mu      sync.Mutex
	stopped bool
	running int
	idle    chan struct{}
}

type transportReservation struct {
	tails *transportTails
	open  bool
}

type transportReservationKey struct{}

func tailsOf(conn *nats.Conn) *transportTails {
	if conn == nil {
		return nil
	}
	dialer, _ := conn.Opts.CustomDialer.(*severableDialer)
	if dialer == nil {
		return nil
	}
	return &dialer.tails
}

func (t *transportTails) admit(ctx context.Context) *transportReservation {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped && !t.heldLocked(ctx) {
		return nil
	}
	t.running++
	return &transportReservation{tails: t, open: true}
}

func (t *transportTails) heldLocked(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	held, _ := ctx.Value(transportReservationKey{}).(*transportReservation)
	return held != nil && held.tails == t && held.open
}

func (r *transportReservation) release() {
	t := r.tails
	t.mu.Lock()
	defer t.mu.Unlock()
	if !r.open {
		return
	}
	r.open = false
	t.running--
	if t.running == 0 && t.idle != nil {
		close(t.idle)
		t.idle = nil
	}
}

func (r *transportReservation) within(ctx context.Context) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, transportReservationKey{}, r)
}

func (t *transportTails) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
}

func (t *transportTails) busy() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	if t.running == 0 {
		return nil
	}
	if t.idle == nil {
		t.idle = make(chan struct{})
	}
	return t.idle
}

func (t *transportTails) join() {
	for idle := t.busy(); idle != nil; idle = t.busy() {
		<-idle
	}
}
