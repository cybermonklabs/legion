package treelock

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var serial atomic.Bool

// UseSerial sets the operator switch fact_scope: serial, read once at boot, under which Take turns
// every scope into Exclusive of the projects it names, the runner (store.TransactScoped) sends every
// write exclusive from its first attempt, and the fact gate admits every caller exclusive: today's
// one turn.
func UseSerial(enabled bool) { serial.Store(enabled) }

// Serial is whether UseSerial set serial.
func Serial() bool { return serial.Load() }

// MinuteReading is one minute of the process's takes: the most distinct trees whose keys were held
// at once, the most transactions holding a composed apply's locks at once (Held.Compose), the
// exclusive takes that waited at least a millisecond and the longest of those waits, the age of
// the oldest exclusive take still waiting, the facts of each type that committed exclusive
// (never nil), and the fallbacks by reason.
type MinuteReading struct {
	Minute                                   time.Time
	Peak, ExclusiveWaits                     int
	ExclusiveWaitMax, ExclusiveWaitingOldest time.Duration
	ExclusiveByType                          map[string]int
	Fallbacks                                map[Fallback]int
	ComposedPeak                             int
}

type factKey struct{}

// fact is the fact a runner's write applies (intake.ApplyFact): its type's name in package
// intake, and whether the fallback census counts it (false where a test seam chose its scope).
type fact struct {
	name   string
	census bool
}

// WithFact is ctx for the write that applies one fact of the type name, such as "BasePush"; census
// is false where a test seam, not ScopeOf, chose the fact's scope.
func WithFact(ctx context.Context, name string, census bool) context.Context {
	return context.WithValue(ctx, factKey{}, fact{name: name, census: census})
}

// FactOf is the fact WithFact named for ctx's write: its type's name, "" for a write that applies
// no fact, and whether the fallback census counts it.
func FactOf(ctx context.Context) (name string, census bool) {
	f, _ := ctx.Value(factKey{}).(fact)
	return f.name, f.census
}

// statistics is what the minute line reads (Minute). trees counts, for each root, the
// transactions that hold its key now, so len(trees) is the number of distinct trees whose facts
// hold their keys at this instant, and peak the greatest such number since the last reading.
var statistics struct {
	sync.Mutex
	trees                        map[string]int
	peak                         int
	composedActive, composedPeak int
	exclusiveWaits               int
	exclusiveWaitMax             time.Duration
	nextWait                     uint64
	waiting                      map[uint64]time.Time
	fallbacks                    map[Fallback]int
	exclusiveByType              map[string]int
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

// NoteExclusiveCommit counts one fact of the type name that committed as an exclusive operation,
// by its scope or after a fallback. The runner calls it after the commit, so a rolled-back attempt
// counts nothing.
func NoteExclusiveCommit(name string) {
	statistics.Lock()
	if statistics.exclusiveByType == nil {
		statistics.exclusiveByType = make(map[string]int)
	}
	statistics.exclusiveByType[name]++
	statistics.Unlock()
}

// startFlight counts roots as held by one more transaction. An exclusive hold names no root.
func startFlight(kind Kind, roots []string) {
	if kind == KindExclusive || len(roots) == 0 {
		return
	}
	statistics.Lock()
	if statistics.trees == nil {
		statistics.trees = make(map[string]int)
	}
	for _, root := range roots {
		statistics.trees[root]++
	}
	statistics.peak = max(statistics.peak, len(statistics.trees))
	statistics.Unlock()
}

// endFlight counts roots as held by one fewer transaction.
func endFlight(kind Kind, roots []string) {
	if kind == KindExclusive || len(roots) == 0 {
		return
	}
	statistics.Lock()
	for _, root := range roots {
		if statistics.trees[root]--; statistics.trees[root] <= 0 {
			delete(statistics.trees, root)
		}
	}
	statistics.Unlock()
}

type exclusiveWaitKey struct{}

// WithExclusiveWait starts the wait of an exclusive attempt at the runner's request for the fact
// gate, where a single daemon's exclusive operation waits for the shared holders of its own pool,
// and ends it after the attempt's exclusive take (Take) or when end is called, whichever comes
// first. Without it, Take times only its own statement, which waits only on another process.
func WithExclusiveWait(ctx context.Context) (context.Context, func()) {
	id := beginExclusiveWait()
	return context.WithValue(ctx, exclusiveWaitKey{}, id), func() { endExclusiveWait(id) }
}

// exclusiveWaitOf is the wait WithExclusiveWait started for ctx's attempt, or a new one.
func exclusiveWaitOf(ctx context.Context) uint64 {
	if id, ok := ctx.Value(exclusiveWaitKey{}).(uint64); ok {
		return id
	}
	return beginExclusiveWait()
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

// Minute is the reading of the minute that ends at now, and starts the next minute's: the peak of
// distinct trees whose keys were held, the peak of transactions holding a composed apply's locks,
// the exclusive takes that waited 1 ms or more and the longest of them, the age of the oldest
// exclusive take still waiting, the facts of each type that committed exclusive ({} when none),
// and the fallbacks. Waits are timed on the process's monotonic clock, whatever clock now is read
// from.
func Minute(now time.Time) MinuteReading {
	statistics.Lock()
	defer statistics.Unlock()
	reading := MinuteReading{
		Minute: now.Truncate(time.Minute), Peak: statistics.peak,
		ExclusiveWaits: statistics.exclusiveWaits, ExclusiveWaitMax: statistics.exclusiveWaitMax,
		ExclusiveByType: statistics.exclusiveByType, Fallbacks: statistics.fallbacks,
		ComposedPeak: statistics.composedPeak,
	}
	if reading.ExclusiveByType == nil {
		reading.ExclusiveByType = map[string]int{}
	}
	for _, started := range statistics.waiting {
		if elapsed := time.Since(started); elapsed > reading.ExclusiveWaitingOldest {
			reading.ExclusiveWaitingOldest = elapsed
		}
	}
	statistics.peak = len(statistics.trees)
	statistics.composedPeak = statistics.composedActive
	statistics.exclusiveWaits = 0
	statistics.exclusiveWaitMax = 0
	statistics.fallbacks = nil
	statistics.exclusiveByType = nil
	return reading
}
