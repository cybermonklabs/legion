package daemon

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
)

type wakeSet[K comparable] struct {
	mu      sync.Mutex
	keys    map[K]bool
	wake    chan struct{}
	compare func(a, b K) int
}

func newWakeSet[K cmp.Ordered]() *wakeSet[K] {
	return newWakeSetBy(cmp.Compare[K])
}

func newWakeSetBy[K comparable](compare func(a, b K) int) *wakeSet[K] {
	return &wakeSet[K]{keys: map[K]bool{}, wake: make(chan struct{}, 1), compare: compare}
}

func (s *wakeSet[K]) add(key K) {
	var zero K
	if s == nil || key == zero {
		return
	}
	s.mu.Lock()
	s.keys[key] = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *wakeSet[K]) take(ctx context.Context) ([]K, bool) {
	select {
	case <-ctx.Done():
		return nil, false
	case <-s.wake:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := slices.SortedFunc(maps.Keys(s.keys), s.compare)
	clear(s.keys)
	return keys, true
}

func (s *wakeSet[K]) waiting() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.keys)
}
