package lists

import (
	"math"
	"sync"
)

type groupTurns struct {
	mu      sync.Mutex
	free    int
	last    uint64
	waiting map[uint64]chan struct{}
}

func newGroupTurns(atOnce int) *groupTurns {
	return &groupTurns{free: atOnce, waiting: make(map[uint64]chan struct{})}
}

func (t *groupTurns) take(group uint64) {
	t.mu.Lock()
	if t.free > 0 {
		t.free--
		t.last = group
		t.mu.Unlock()
		return
	}
	turn := make(chan struct{})
	t.waiting[group] = turn
	t.mu.Unlock()
	<-turn
}

func (t *groupTurns) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.waiting) == 0 {
		t.free++
		return
	}
	t.last = t.next()
	close(t.waiting[t.last])
	delete(t.waiting, t.last)
}

func (t *groupTurns) next() uint64 {
	lowest, above := uint64(math.MaxUint64), uint64(math.MaxUint64)
	for group := range t.waiting {
		lowest = min(lowest, group)
		if group > t.last {
			above = min(above, group)
		}
	}
	if above != math.MaxUint64 {
		return above
	}
	return lowest
}
