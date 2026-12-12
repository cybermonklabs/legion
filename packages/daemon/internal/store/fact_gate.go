package store

import (
	"context"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// SharedFacts is the maximum number of shared fact transactions per pool.
const SharedFacts = 8

type factGate struct {
	mu                             sync.Mutex
	readers                        int
	writer                         bool
	waitingReaders, waitingWriters int
	changed                        chan struct{}
}

// notify wakes all waiters. The next waiter creates the next generation's channel.
func (g *factGate) notify() {
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

// FactGateWaiting is how many transactions of the pool wait for its fact gate now, shared and
// exclusive together: the in-process part of a write's wait behind another, which pg_locks does
// not show, since a waiter holds no connection.
func (p *Pool) FactGateWaiting() int {
	p.gate.mu.Lock()
	defer p.gate.mu.Unlock()
	return p.gate.waitingReaders + p.gate.waitingWriters
}

// FactGate takes a writer-preferring turn, without holding a database connection while waiting.
func (p *Pool) FactGate(ctx context.Context, exclusive bool) (func(), error) {
	exclusive = exclusive || treelock.Serial()
	g := &p.gate
	g.mu.Lock()
	if exclusive {
		g.waitingWriters++
	} else {
		g.waitingReaders++
	}
	for {
		if err := ctx.Err(); err != nil {
			if exclusive {
				g.waitingWriters--
			} else {
				g.waitingReaders--
			}
			g.notify()
			g.mu.Unlock()
			return nil, err
		}
		available := !g.writer && ((exclusive && g.readers == 0) || (!exclusive && g.waitingWriters == 0 && g.readers < SharedFacts))
		if available {
			if exclusive {
				g.waitingWriters--
				g.writer = true
			} else {
				g.waitingReaders--
				g.readers++
			}
			g.mu.Unlock()
			return sync.OnceFunc(func() {
				g.mu.Lock()
				if exclusive {
					g.writer = false
				} else {
					g.readers--
				}
				g.notify()
				g.mu.Unlock()
			}), nil
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		}
		g.mu.Lock()
	}
}
