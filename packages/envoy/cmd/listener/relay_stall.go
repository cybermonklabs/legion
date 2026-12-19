package main

// The stall watch: whether the listener process went unscheduled long enough that a frame's
// receipt wait counted time the session could not have answered in (restampAfterStall).

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// relayStallTick is how often the stall watch ticks; relayStallGap is how far apart two of its
// ticks may come before it takes the process for not scheduled in between (relayStallWatch).
const (
	relayStallTick = 100 * time.Millisecond
	relayStallGap  = time.Second
)

// relayStallWatch tells whether the listener process went unscheduled - stopped, or starved by a
// loaded box - for longer than relayStallGap after a given moment. It ticks on the wall clock, and
// a gap between two ticks past relayStallGap is such a stretch; so is the stretch since its last
// tick, when that is past relayStallGap, which a relay that runs again before the watch does
// reads. A frame published before such a stretch may have been written to the connection only
// after it, since a publish only buffers, so its receipt wait counted time the session could not
// have answered in (sessionRelays.restampAfterStall). Its moments are offsets from its first
// reading, so they carry the monotonic clock.
type relayStallWatch struct {
	once     sync.Once
	base     time.Time
	lastTick atomic.Int64
	gapEnd   atomic.Int64
}

// now is the watch's present, as an offset from its first reading.
func (w *relayStallWatch) now() time.Duration {
	w.once.Do(func() { w.base = time.Now() })
	return time.Since(w.base)
}

// start ticks the watch until ctx ends.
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

// stalledSince reports whether the process went unscheduled for longer than relayStallGap after
// at, one of the watch's moments: a gap the watch has seen end since, which began after at since
// the process ran at at, or the stretch since its last tick.
func (w *relayStallWatch) stalledSince(at time.Duration) bool {
	return time.Duration(w.gapEnd.Load()) > at || w.now()-time.Duration(w.lastTick.Load()) > relayStallGap
}

// restampAfterStall gives every frame run has unanswered a receipt wait from now, on the relay's
// clock, when the process went unscheduled after the oldest of them was published
// (relayStallWatch), and reports whether it did: such a frame may have reached the session only
// once the process ran again, so the time the receipt wait counted says nothing of the session.
// The frames keep their order (release sorts by sentAt and then sentSeq).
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
