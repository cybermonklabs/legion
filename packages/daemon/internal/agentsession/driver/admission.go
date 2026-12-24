package driver

import (
	"context"
	"sync"
)

// slot is what a lease holds in its driver's admission until the log stores its mark.
type slot int

const (
	noSlot slot = iota
	// shared is a lease not yet marked resumed: a death of the process now charges its session.
	shared
	// exclusive is a suspect's lease not yet marked: it runs with no other unmarked lease.
	exclusive
)

// admission keeps the sessions of one driver that a death of its process would charge apart from
// a suspect, a session that may cause that death: a suspect runs unmarked only while no other
// lease of the driver is, and no other lease starts or gives up its mark meanwhile. A waiting
// suspect goes before new leases, so the unmarked ones mark and it starts.
type admission struct {
	mu       sync.Mutex
	unmarked int
	suspect  bool
	waiting  int
	// changed closes when a slot is let go or a waiting suspect gives up.
	changed chan struct{}
}

// enter waits for want, or until ctx ends.
func (a *admission) enter(ctx context.Context, want slot) error {
	a.mu.Lock()
	if want == exclusive {
		a.waiting++
	}
	for !a.free(want) {
		changed := a.changes()
		a.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			a.mu.Lock()
			if want == exclusive {
				a.waiting--
				a.broadcast()
			}
			a.mu.Unlock()
			return ctx.Err()
		}
		a.mu.Lock()
	}
	a.take(want)
	a.mu.Unlock()
	return nil
}

// enterAlone takes the exclusive slot when no other lease is unmarked and no suspect waits, and
// reports that it did; else it waits for a shared one.
func (a *admission) enterAlone(ctx context.Context) (slot, error) {
	a.mu.Lock()
	if a.free(exclusive) && a.waiting == 0 {
		a.suspect = true
		a.mu.Unlock()
		return exclusive, nil
	}
	a.mu.Unlock()
	return shared, a.enter(ctx, shared)
}

func (a *admission) free(want slot) bool {
	if want == exclusive {
		return !a.suspect && a.unmarked == 0
	}
	return !a.suspect && a.waiting == 0
}

func (a *admission) take(want slot) {
	if want == exclusive {
		a.waiting--
		a.suspect = true
		return
	}
	a.unmarked++
}

// share turns an exclusive slot that turned out to hold no suspect into a shared one.
func (a *admission) share() {
	a.mu.Lock()
	a.suspect = false
	a.unmarked++
	a.broadcast()
	a.mu.Unlock()
}

func (a *admission) leave(held slot) {
	if held == noSlot {
		return
	}
	a.mu.Lock()
	if held == exclusive {
		a.suspect = false
	} else {
		a.unmarked--
	}
	a.broadcast()
	a.mu.Unlock()
}

func (a *admission) changes() chan struct{} {
	if a.changed == nil {
		a.changed = make(chan struct{})
	}
	return a.changed
}

func (a *admission) broadcast() {
	if a.changed != nil {
		close(a.changed)
		a.changed = nil
	}
}
