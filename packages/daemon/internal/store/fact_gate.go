package store

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// SharedFacts is the maximum number of shared fact transactions per pool.
const SharedFacts = 8

// factGate is the pool's fact gate: its holders, at most SharedFacts shared or one exclusive, and
// its waiters in arrival order, each with the channel its admission closes.
type factGate struct {
	mu      sync.Mutex
	readers int
	writer  bool
	queue   []*gateWaiter
}

// gateWaiter is one waiter of the gate: its mode, and the channel closed once it holds the gate.
type gateWaiter struct {
	exclusive bool
	admitted  chan struct{}
}

// fits is whether a holder of the mode can hold the gate beside its holders now.
func (g *factGate) fits(exclusive bool) bool {
	if g.writer {
		return false
	}
	if exclusive {
		return g.readers == 0
	}
	return g.readers < SharedFacts
}

// hold makes a holder of the mode one of the gate's holders, and leave takes one away.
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

// admit hands the gate to its waiters in arrival order while the first of them fits: a waiter never
// passes one that came before it, so a holder that asks again at once waits behind every waiter.
func (g *factGate) admit() {
	for len(g.queue) != 0 && g.fits(g.queue[0].exclusive) {
		first := g.queue[0]
		g.queue = g.queue[1:]
		g.hold(first.exclusive)
		close(first.admitted)
	}
}

// releaser is a holder's idempotent release: it leaves the gate and admits who now fits.
func (g *factGate) releaser(exclusive bool, observer lockobserve.Observer, acquired time.Time) func() {
	return sync.OnceFunc(func() {
		var released time.Time
		g.mu.Lock()
		g.leave(exclusive)
		if !acquired.IsZero() {
			released = time.Now()
		}
		g.admit()
		g.mu.Unlock()
		if !acquired.IsZero() {
			observer.LockHeld("fact_turn", released.Sub(acquired))
		}
	})
}

// FactGateWaiting is how many transactions of the pool wait for its fact gate now, shared and
// exclusive together: the in-process part of a write's wait behind another, which pg_locks does
// not show, since a waiter holds no connection.
func (p *Pool) FactGateWaiting() int {
	p.gate.mu.Lock()
	defer p.gate.mu.Unlock()
	return len(p.gate.queue)
}

// FactGate takes a turn of the pool's fact gate, without holding a database connection while it
// waits: at most SharedFacts shared holders, or one exclusive holder, admitted in the order they
// asked. So a later shared request waits behind a waiting exclusive one (writer preference), and
// under treelock.Serial, where every caller is exclusive, the gate is the one turn in arrival
// order. A caller whose ctx ends while it waits holds nothing. The release is idempotent.
func (p *Pool) FactGate(ctx context.Context, exclusive bool) (func(), error) {
	exclusive = exclusive || treelock.Serial()
	g := &p.gate
	observer := p.pg.LockObserver()
	wait := lockobserve.Start(observer, "fact_turn")
	g.mu.Lock()
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		wait.Finish(nil, lockobserve.Failed)
		return nil, err
	}
	if len(g.queue) == 0 && g.fits(exclusive) {
		g.hold(exclusive)
		g.mu.Unlock()
		return g.releaser(exclusive, observer, wait.Finish(nil, lockobserve.Taken)), nil
	}
	waiter := &gateWaiter{exclusive: exclusive, admitted: make(chan struct{})}
	g.queue = append(g.queue, waiter)
	g.mu.Unlock()
	select {
	case <-waiter.admitted:
		return g.releaser(exclusive, observer, wait.Finish(nil, lockobserve.Taken)), nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	select {
	case <-waiter.admitted:
		// Admitted as its ctx ended: the turn goes to the next waiter.
		g.leave(exclusive)
	default:
		g.queue = slices.DeleteFunc(g.queue, func(queued *gateWaiter) bool { return queued == waiter })
	}
	// A waiter behind this one may fit now.
	g.admit()
	g.mu.Unlock()
	wait.Finish(nil, lockobserve.Failed)
	return nil, ctx.Err()
}
