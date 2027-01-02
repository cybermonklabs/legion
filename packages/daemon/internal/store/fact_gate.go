package store

import (
	"context"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const SharedFacts = 8

type factGate struct {
	mu      sync.Mutex
	readers int
	writer  bool
	queue   []*gateWaiter
}

type gateWaiter struct {
	exclusive bool
	admitted  chan struct{}
}

func (g *factGate) fits(exclusive bool) bool {
	if g.writer {
		return false
	}
	if exclusive {
		return g.readers == 0
	}
	return g.readers < SharedFacts
}

func (g *factGate) hold(exclusive bool) {
	if exclusive {
		g.writer = true
	} else {
		g.readers++
	}
}

func (g *factGate) leave(exclusive bool) {
	if exclusive {
		g.writer = false
	} else {
		g.readers--
	}
}

func (g *factGate) admit() {
	for len(g.queue) != 0 && g.fits(g.queue[0].exclusive) {
		first := g.queue[0]
		g.queue = g.queue[1:]
		g.hold(first.exclusive)
		close(first.admitted)
	}
}

func (g *factGate) releaser(exclusive bool) func() {
	return sync.OnceFunc(func() {
		g.mu.Lock()
		g.leave(exclusive)
		g.admit()
		g.mu.Unlock()
	})
}

func (p *Pool) FactGateWaiting() int {
	p.gate.mu.Lock()
	defer p.gate.mu.Unlock()
	return len(p.gate.queue)
}

func (p *Pool) FactGate(ctx context.Context, exclusive bool) (func(), error) {
	exclusive = exclusive || treelock.Serial()
	g := &p.gate
	g.mu.Lock()
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return nil, err
	}
	if len(g.queue) == 0 && g.fits(exclusive) {
		g.hold(exclusive)
		g.mu.Unlock()
		return g.releaser(exclusive), nil
	}
	waiter := &gateWaiter{exclusive: exclusive, admitted: make(chan struct{})}
	g.queue = append(g.queue, waiter)
	g.mu.Unlock()
	select {
	case <-waiter.admitted:
		return g.releaser(exclusive), nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-waiter.admitted:
		g.leave(exclusive)
	default:
		g.queue = slices.DeleteFunc(g.queue, func(queued *gateWaiter) bool { return queued == waiter })
	}
	g.admit()
	return nil, ctx.Err()
}
