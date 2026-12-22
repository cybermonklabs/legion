package treelock

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var serial atomic.Bool

// UseSerial sets the operator switch fact_scope: serial, read once at boot, under which Take turns
// every scope into Exclusive and the fact gate admits every caller exclusive: today's one turn.
func UseSerial(enabled bool) { serial.Store(enabled) }

// Serial is whether UseSerial set serial.
func Serial() bool { return serial.Load() }

// MinuteReading is one minute of the process's takes, for C3's minute line: the most shared holds
// at once, the exclusive takes that waited at least a millisecond and the longest of those waits,
// how long the oldest exclusive take still waiting has waited, the fallbacks by reason, and the most
// transactions at once that held a composed apply's locks (ComposedPeak, Held.Compose).
type MinuteReading struct {
	Minute                                   time.Time
	Peak, ExclusiveWaits                     int
	ExclusiveWaitMax, ExclusiveWaitingOldest time.Duration
	Fallbacks                                map[Fallback]int
	ComposedPeak                             int
}

var statistics struct {
	sync.Mutex
	active, peak                 int
	composedActive, composedPeak int
	exclusiveWaits               int
	exclusiveWaitMax             time.Duration
	nextWait                     uint64
	waiting                      map[uint64]time.Time
	fallbacks                    map[Fallback]int
}

func startComposed() {
	statistics.Lock()
	statistics.composedActive++
	statistics.composedPeak = max(statistics.composedPeak, statistics.composedActive)
	statistics.Unlock()
}

func endComposed() {
	statistics.Lock()
	statistics.composedActive--
	statistics.Unlock()
}

func startFlight(kind Kind) {
	if kind == KindExclusive {
		return
	}
	statistics.Lock()
	statistics.active++
	if statistics.active > statistics.peak {
		statistics.peak = statistics.active
	}
	statistics.Unlock()
}

func endFlight(kind Kind) {
	if kind == KindExclusive {
		return
	}
	statistics.Lock()
	statistics.active--
	statistics.Unlock()
}

func beginExclusiveWait() uint64 {
	statistics.Lock()
	defer statistics.Unlock()
	if statistics.waiting == nil {
		statistics.waiting = make(map[uint64]time.Time)
	}
	statistics.nextWait++
	statistics.waiting[statistics.nextWait] = time.Now()
	return statistics.nextWait
}

func endExclusiveWait(id uint64) {
	now := time.Now()
	statistics.Lock()
	defer statistics.Unlock()
	start, ok := statistics.waiting[id]
	if !ok {
		return
	}
	delete(statistics.waiting, id)
	elapsed := now.Sub(start)
	if elapsed >= time.Millisecond {
		statistics.exclusiveWaits++
		if elapsed > statistics.exclusiveWaitMax {
			statistics.exclusiveWaitMax = elapsed
		}
	}
}

// NoteFallback counts one retry of the write what under another scope for reason, and logs it.
func NoteFallback(what string, reason Fallback) {
	statistics.Lock()
	if statistics.fallbacks == nil {
		statistics.fallbacks = make(map[Fallback]int)
	}
	statistics.fallbacks[reason]++
	statistics.Unlock()
	slog.Warn("tree lock: retrying transaction", "operation", what, "reason", reason)
}

// Minute is the reading of the minute up to now, and resets the minute's counters (C3's line).
func Minute(now time.Time) MinuteReading {
	statistics.Lock()
	defer statistics.Unlock()
	reading := MinuteReading{
		Minute: now.Truncate(time.Minute), Peak: statistics.peak,
		ExclusiveWaits: statistics.exclusiveWaits, ExclusiveWaitMax: statistics.exclusiveWaitMax,
		Fallbacks: statistics.fallbacks, ComposedPeak: statistics.composedPeak,
	}
	for _, started := range statistics.waiting {
		if elapsed := now.Sub(started); elapsed > reading.ExclusiveWaitingOldest {
			reading.ExclusiveWaitingOldest = elapsed
		}
	}
	statistics.peak = statistics.active
	statistics.composedPeak = statistics.composedActive
	statistics.exclusiveWaits = 0
	statistics.exclusiveWaitMax = 0
	statistics.fallbacks = nil
	return reading
}
