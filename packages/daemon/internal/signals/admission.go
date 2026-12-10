package signals

import (
	"slices"
	"time"
)

// The pure decision for ordinary new runs: one pass's snapshot, kind and mode.
// Admission supplies the persisted permission boundary and the current judged line.

// Mode is how a pass admits an ordinary new run.
type Mode string

const (
	// Off is the ceiling alone, at every kind of pass. It is the zero value.
	Off Mode = ""
	// Ceiling is admission by signals under the cap as a ceiling: a start takes a slot while no
	// signal that has a limit binds and the active count is below the ceiling.
	Ceiling Mode = "ceiling"
)

// Or is m where it names a mode, and other where it is Off.
func (m Mode) Or(other Mode) Mode {
	if m != Off {
		return m
	}
	return other
}

// PassKind is the fact's kind. With signals enabled, ticks start no ordinary new runs.
type PassKind string

const (
	// PassEvent is the pass of every fact but the tick and the deadline.
	PassEvent PassKind = "event"
	// PassTick is the pass of the daemon's periodic tick.
	PassTick PassKind = "tick"
	// PassDeadline is the pass of a signal's deadline: the moment a signal would cross its limit
	// with no event.
	PassDeadline PassKind = "deadline"
)

// Reading is one signal as a pass reads it: its value at the pass and its limit, nil where none is
// set. A signal with no limit holds no start, and neither does one that is not recorded.
type Reading struct {
	Value
	Limit *float64
}

// Holds says whether the signal holds a start: a limit is set, the signal is recorded and at or
// above the limit (Value.Binds).
func (r Reading) Holds() bool { return r.Limit != nil && r.Value.Binds(*r.Limit) }

// Snapshot is what a pass reads of the signals, supplied by its caller once for the pass: the mode
// it admits in where its rule names none, the moment of the pass, and each signal's reading by
// name. A signal with no reading holds no start.
type Snapshot struct {
	Mode     Mode
	At       time.Time
	Readings map[string]Reading
}

// Limit is the limit set on the signal name, and whether one is set.
func (s Snapshot) Limit(name string) (float64, bool) {
	limit := s.Readings[name].Limit
	if limit == nil {
		return 0, false
	}
	return *limit, true
}

// Holding is the name of each signal that holds a start, in the order Names gives them.
func (s Snapshot) Holding() []string {
	var holding []string
	for _, name := range order {
		if s.Readings[name].Holds() {
			holding = append(holding, name)
		}
	}
	return holding
}

// Verdict is the signal decision for one ordinary new run.
type Verdict string

const (
	// Starts lets the entry take a slot.
	Starts Verdict = "starts"
	// HeldByTick holds a new run until an event or deadline pass.
	HeldByTick Verdict = "tick"
	// HeldByCap holds it because the active count fills the ceiling.
	HeldByCap Verdict = "cap"
	// HeldBySignal holds it because a signal with a limit binds.
	HeldBySignal Verdict = "signal"
)

// Lets says whether the verdict lets the entry take a slot.
func (v Verdict) Lets() bool { return v == Starts }

// Decide judges an ordinary new run against the shared active count and ceiling.
// Off removes only the signal and tick restrictions. No decision releases a slot or
// changes a run permit.
func Decide(mode Mode, kind PassKind, s Snapshot, capped, ceiling int) Verdict {
	if !StartsNewRuns(mode, kind) {
		return HeldByTick
	}
	if mode == Off {
		if capped < ceiling {
			return Starts
		}
		return HeldByCap
	}
	switch {
	case capped >= ceiling:
		return HeldByCap
	case len(s.Holding()) > 0:
		return HeldBySignal
	default:
		return Starts
	}
}

// StartsNewRuns says whether this pass may admit ordinary new runs. Deadline writers
// that cannot do so preserve a due firing (KeepsDue).
func StartsNewRuns(mode Mode, kind PassKind) bool {
	return mode == Off || kind != PassTick
}

// Crossing is the moment a signal would next cross with no event.
type Crossing struct {
	Signal string
	At     time.Time
}

// Earliest is the earliest of crossings, the first of them among crossings at one moment, and
// whether there is one: the project's deadline.
func Earliest(crossings []Crossing) (Crossing, bool) {
	if len(crossings) == 0 {
		return Crossing{}, false
	}
	return slices.MinFunc(crossings, func(a, b Crossing) int { return a.At.Compare(b.At) }), true
}
