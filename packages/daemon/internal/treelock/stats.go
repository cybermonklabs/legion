package treelock

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var serial atomic.Bool

func UseSerial(enabled bool) { serial.Store(enabled) }

func Serial() bool { return serial.Load() }

type MinuteReading struct {
	Minute                                   time.Time
	Peak, ExclusiveWaits                     int
	ExclusiveWaitMax, ExclusiveWaitingOldest time.Duration
	Fallbacks                                map[Fallback]int
}

var statistics struct {
	sync.Mutex
	active, peak     int
	exclusiveWaits   int
	exclusiveWaitMax time.Duration
	nextWait         uint64
	waiting          map[uint64]time.Time
	fallbacks        map[Fallback]int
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

func NoteFallback(what string, reason Fallback, cause error) {
	statistics.Lock()
	if statistics.fallbacks == nil {
		statistics.fallbacks = make(map[Fallback]int)
	}
	statistics.fallbacks[reason]++
	statistics.Unlock()
	slog.Warn("tree lock: retrying transaction", "operation", what, "reason", reason, "cause", cause)
}

func Minute(now time.Time) MinuteReading {
	statistics.Lock()
	defer statistics.Unlock()
	reading := MinuteReading{
		Minute: now.Truncate(time.Minute), Peak: statistics.peak,
		ExclusiveWaits: statistics.exclusiveWaits, ExclusiveWaitMax: statistics.exclusiveWaitMax,
		Fallbacks: statistics.fallbacks,
	}
	for _, started := range statistics.waiting {
		if elapsed := now.Sub(started); elapsed > reading.ExclusiveWaitingOldest {
			reading.ExclusiveWaitingOldest = elapsed
		}
	}
	statistics.peak = statistics.active
	statistics.exclusiveWaits = 0
	statistics.exclusiveWaitMax = 0
	statistics.fallbacks = nil
	return reading
}
