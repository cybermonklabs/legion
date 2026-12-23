package signals

import (
	"slices"
	"time"
)

type Mode string

const (
	Off     Mode = ""
	Ceiling Mode = "ceiling"
)

func (m Mode) Or(other Mode) Mode {
	if m != Off {
		return m
	}
	return other
}

type PassKind string

const (
	PassEvent    PassKind = "event"
	PassTick     PassKind = "tick"
	PassDeadline PassKind = "deadline"
)

type Reading struct {
	Value
	Limit *float64
}

func (r Reading) Holds() bool { return r.Limit != nil && r.Value.Binds(*r.Limit) }

type Snapshot struct {
	Mode     Mode
	At       time.Time
	Readings map[string]Reading
}

func (s Snapshot) Limit(name string) (float64, bool) {
	limit := s.Readings[name].Limit
	if limit == nil {
		return 0, false
	}
	return *limit, true
}

func (s Snapshot) Holding() []string {
	var holding []string
	for _, name := range order {
		if s.Readings[name].Holds() {
			holding = append(holding, name)
		}
	}
	return holding
}

type Verdict string

const (
	Starts       Verdict = "starts"
	HeldByTick   Verdict = "tick"
	HeldByCap    Verdict = "cap"
	HeldBySignal Verdict = "signal"
)

func (v Verdict) Lets() bool { return v == Starts }

func Decide(mode Mode, kind PassKind, s Snapshot, capped, ceiling int) Verdict {
	if mode == Off {
		if capped < ceiling {
			return Starts
		}
		return HeldByCap
	}
	if kind == PassTick {
		return HeldByTick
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

type Crossing struct {
	Signal string
	At     time.Time
}

func Earliest(crossings []Crossing) (Crossing, bool) {
	if len(crossings) == 0 {
		return Crossing{}, false
	}
	return slices.MinFunc(crossings, func(a, b Crossing) int { return a.At.Compare(b.At) }), true
}
