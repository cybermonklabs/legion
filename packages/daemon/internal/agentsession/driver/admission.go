package driver

import (
	"context"
	"sync"
)

type slot int

const (
	noSlot slot = iota
	shared
	exclusive
)

type admission struct {
	mu       sync.Mutex
	unmarked int
	suspect  bool
	waiting  int
	changed  chan struct{}
}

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
