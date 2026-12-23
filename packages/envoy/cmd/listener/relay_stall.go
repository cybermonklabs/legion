package main

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const (
	relayStallTick = 100 * time.Millisecond
	relayStallGap  = time.Second
)

type relayStallWatch struct {
	once     sync.Once
	base     time.Time
	lastTick atomic.Int64
	gapEnd   atomic.Int64
}

func (w *relayStallWatch) now() time.Duration {
	w.once.Do(func() { w.base = time.Now() })
	return time.Since(w.base)
}

func (w *relayStallWatch) start(ctx context.Context) {
	w.lastTick.Store(int64(w.now()))
	go func() {
		ticker := time.NewTicker(relayStallTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			now := w.now()
			if now-time.Duration(w.lastTick.Load()) > relayStallGap {
				w.gapEnd.Store(int64(now))
			}
			w.lastTick.Store(int64(now))
		}
	}()
}

func (w *relayStallWatch) stalledSince(at time.Duration) bool {
	return time.Duration(w.gapEnd.Load()) > at || w.now()-time.Duration(w.lastTick.Load()) > relayStallGap
}

func (m *sessionRelays) restampAfterStall(run *relayRun, now time.Time) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if len(run.unanswered) == 0 || !m.stalls.stalledSince(run.unanswered[0].sentWall) {
		return false
	}
	wall := m.stalls.now()
	for _, frame := range run.unanswered {
		frame.sentAt, frame.sentWall = now, wall
	}
	return true
}
