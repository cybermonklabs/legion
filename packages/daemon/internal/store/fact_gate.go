package store

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const SharedFacts = 8

type factGate struct {
	mu      sync.Mutex
	readers int
	writer  bool
	queue   []*gateWaiter
	metrics *factGateMetrics
}

type gateWaiter struct {
	exclusive  bool
	admitted   chan struct{}
	admittedAt time.Time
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
		first.admittedAt = time.Now()
		close(first.admitted)
	}
}

func (g *factGate) releaser(exclusive bool, timing factGateTiming, admitted time.Time) func() {
	return sync.OnceFunc(func() {
		started := time.Now()
		g.mu.Lock()
		left := time.Now()
		g.leave(exclusive)
		g.admit()
		g.mu.Unlock()
		timing.released(admitted, started, left, time.Now())
	})
}

func (p *Pool) FactGateWaiting() int {
	p.gate.mu.Lock()
	defer p.gate.mu.Unlock()
	return len(p.gate.queue)
}

func (p *Pool) FactGate(ctx context.Context, exclusive bool) (func(), error) {
	started := time.Now()
	exclusive = exclusive || treelock.Serial()
	g := &p.gate
	g.mu.Lock()
	mode := "shared"
	if exclusive {
		mode = "exclusive"
	}
	source, _ := ctx.Value(factGateSourceKey{}).(string)
	timing := factGateTiming{metrics: g.metrics, mode: mode, source: source, started: started}
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		timing.waitEnded(time.Now(), "cancelled")
		return nil, err
	}
	if len(g.queue) == 0 && g.fits(exclusive) {
		g.hold(exclusive)
		admitted := time.Now()
		g.mu.Unlock()
		timing.waitEnded(admitted, "admitted")
		return g.releaser(exclusive, timing, admitted), nil
	}
	waiter := &gateWaiter{exclusive: exclusive, admitted: make(chan struct{})}
	g.queue = append(g.queue, waiter)
	g.mu.Unlock()
	select {
	case <-waiter.admitted:
		timing.waitEnded(waiter.admittedAt, "admitted")
		return g.releaser(exclusive, timing, waiter.admittedAt), nil
	case <-ctx.Done():
	}
	cancelled := time.Now()
	g.mu.Lock()
	var left time.Time
	select {
	case <-waiter.admitted:
		left = time.Now()
		g.leave(exclusive)
	default:
		g.queue = slices.DeleteFunc(g.queue, func(queued *gateWaiter) bool { return queued == waiter })
	}
	g.admit()
	g.mu.Unlock()
	timing.waitEnded(cancelled, "cancelled")
	if !left.IsZero() {
		timing.holdEnded(waiter.admittedAt, left)
	}
	return nil, ctx.Err()
}
