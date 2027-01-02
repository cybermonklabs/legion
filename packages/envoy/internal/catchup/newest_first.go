package catchup

import (
	"context"
	"slices"
	"sync"
)

type newestFirst struct {
	mu      sync.Mutex
	atOnce  int
	taken   int
	waiting []chan struct{}
}

func (n *newestFirst) take(waiting context.Context) bool {
	n.mu.Lock()
	if n.taken < n.atOnce {
		n.taken++
		n.mu.Unlock()
		return true
	}
	given := make(chan struct{})
	n.waiting = append(n.waiting, given)
	n.mu.Unlock()
	select {
	case <-given:
		return true
	case <-waiting.Done():
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if at := slices.Index(n.waiting, given); at >= 0 {
		n.waiting = slices.Delete(n.waiting, at, at+1)
		return false
	}
	n.handOver()
	return false
}

func (n *newestFirst) release() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.handOver()
}

func (n *newestFirst) handOver() {
	last := len(n.waiting) - 1
	if last < 0 {
		n.taken--
		return
	}
	close(n.waiting[last])
	n.waiting = slices.Delete(n.waiting, last, last+1)
}
