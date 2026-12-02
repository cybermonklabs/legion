package signals

import (
	"slices"
	"time"
)

// The pure half of admission by signals: what a pass reads of the signals (Snapshot), the kind of
// pass that reads it (PassKind), the mode it admits in (Mode), and what the rule decides for one
// entry below P0 that takes a slot of the cap (Decide). The daemon's admission pass runs it on the
// snapshot its caller supplies.

// Mode is how a pass admits an entry below P0 that takes a slot of the cap.
type Mode string

const (
	// Off is the cap as it stands today: a start takes a slot while the holders below P0 are
	// fewer than the cap, at every kind of pass. It is the zero value.
	Off Mode = ""
	// Ceiling is admission by signals under the cap as a ceiling: a start takes a slot while no
	// signal that has a limit binds and the holders below P0 are fewer than the ceiling.
	Ceiling Mode = "ceiling"
)

// Or is m where it names a mode, and other where it is Off.
func (m Mode) Or(other Mode) Mode {
	if m != Off {
		return m
	}
	return other
}

// PassKind is the kind of the fact whose admission pass is judged. A pass admits below P0 by
// signals only at an event or at a signal's deadline, never at the daemon's tick.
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

// Verdict is what a rule decides for one entry below P0 that takes a slot of the cap.
type Verdict string

const (
	// Starts lets the entry take a slot.
	Starts Verdict = "starts"
	// HeldByTick holds it because the pass is a tick, which starts nothing below P0 by signals.
	HeldByTick Verdict = "tick"
	// HeldByCap holds it because the holders below P0 fill the ceiling.
	HeldByCap Verdict = "cap"
	// HeldBySignal holds it because a signal with a limit binds.
	HeldBySignal Verdict = "signal"
)

// Lets says whether the verdict lets the entry take a slot.
func (v Verdict) Lets() bool { return v == Starts }

// Decide is what the rule decides, in mode, for an entry below P0 that takes a slot of the cap at a
// pass of kind, given the snapshot s the pass read, the holders below P0 that the cap counts
// (capped) and the cap as a ceiling. A pass that starts no such entry (StartsBelowP0) holds it.
// Under Off it is the cap as it stands today. Otherwise a pass at an event or a deadline holds the
// entry where the holders fill the ceiling, and where a signal with a limit binds. It is a pure
// function of its arguments, and it takes no slot from a holder.
func Decide(mode Mode, kind PassKind, s Snapshot, capped, ceiling int) Verdict {
	if !StartsBelowP0(mode, kind) {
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

// StartsBelowP0 says whether a pass of kind in mode may start an entry below P0 that takes a slot
// of the cap: every pass under Off, and every pass but a tick's in another mode. Decide holds every
// such entry at a pass it answers false for (HeldByTick), and admit's commitDeadline states the
// rule of the deadline it serves (KeepsDue).
func StartsBelowP0(mode Mode, kind PassKind) bool {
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
