// Package signals holds R11's signals as the daemon's code defines them: each signal's value at a
// moment, and the next moment after it at which the signal would cross a limit if no new event
// came. It imports the standard library alone, so the replay of a recorded window and the daemon's
// own admission pass read one definition, and nothing in the daemon imports the replay.
//
// A caller supplies what it knows as plain values: the moments of its holders, kills and waits,
// the provider's minutes, and where its record holds each signal (Coverage). The replay reads
// them from a window's files and from the models fitted on the window; the daemon reads them
// from its events. Coverage edges, minutes of the future the record already holds, and the decoding
// of files and events stay with the caller.
//
// Every crossing is computed by the comparison a reading makes (Value.Binds): a moment is a
// crossing where the signal binds at it by that comparison and did not bind before, or the other
// way round. A signal that is not recorded at a moment, and a signal with no limit, bind nothing.
package signals

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"sort"
	"time"
)

// The signals of R11 by name. The provider's signal is its headroom alone.
const (
	Idle      = "idle"
	Queue     = "queue"
	Provider  = "provider"
	Kills     = "kills"
	Approvals = "approvals"
)

// order is every signal a limit can name, in R11's order.
var order = []string{Idle, Queue, Provider, Kills, Approvals}

// Names is every signal a limit can name, in R11's order: the idle share, the merge queue's wait,
// the provider's headroom, the memory guard's kills and the approvals.
func Names() []string { return slices.Clone(order) }

// DefaultIdleAfter is d, how long a slot holder has been idle before the idle signal counts it: an
// hour, as R11 gives it. The comparison also reads d at 10 minutes and at 4 hours.
const DefaultIdleAfter = time.Hour

// The spans a signal counts its events over: the merge queue's exits over the 6 hours before a
// moment, and the memory guard's kills over the hour before it.
const (
	QueueExitSpan = 6 * time.Hour
	KillSpan      = time.Hour
)

// Value is one signal at a moment: its value, lower being better for every signal, and whether the
// caller's record holds the signal there. A signal with no record is unrecorded, never zero, and
// binds no rule.
type Value struct {
	Recorded bool
	Value    float64
}

// Binds says whether the signal holds admission against limit: it is recorded and at or above the
// limit, since a rule admits while each signal is under its limit. It is the one comparison of a
// limit with a signal, the one a reading and every crossing make.
func (v Value) Binds(limit float64) bool { return v.Recorded && v.Value >= limit }

// Coverage is what a caller knows of where its record holds a signal: Held answers whether it does
// at a moment, nil where it does at every moment (the daemon's own), and Edges is each moment after
// the one asked about at which Held changes its answer, so that the end of a record is a crossing
// of a signal that binds there. The zero value is a record with no gap and no edge.
type Coverage struct {
	Held  func(time.Time) bool
	Edges []time.Time
}

// held says whether the record holds the signal at at.
func (c Coverage) held(at time.Time) bool { return c.Held == nil || c.Held(at) }

// FirstChange is the first of moments after at at which binds answers otherwise than at at, and
// whether one does. It sorts moments in place.
func FirstChange(at time.Time, moments []time.Time, binds func(time.Time) bool) (time.Time, bool) {
	slices.SortFunc(moments, time.Time.Compare)
	now := binds(at)
	for _, moment := range slices.CompactFunc(moments, time.Time.Equal) {
		if moment.After(at) && binds(moment) != now {
			return moment, true
		}
	}
	return time.Time{}, false
}

// KeepsDue says whether a writer of a project's deadline at at leaves the committed deadline, due
// at due (set false for none), as it stands, startsBelowP0 saying whether the writer may start an
// issue below P0 (StartsBelowP0). admit's commitDeadline states the rule.
func KeepsDue(due time.Time, set bool, at time.Time, startsBelowP0 bool) bool {
	return set && !at.Before(due) && !startsBelowP0
}

// steps is the step of each series' value, by its name of Names() (S6 of the tool's spec).
var steps = map[string]float64{Idle: 0.05, Queue: 0.25, Provider: 0.10, Kills: 5, Approvals: 5}

// Steps is the step of each series' value, by its name of Names() (S6 of the tool's spec): 0.05 of
// the idle share, 0.25 hours of the merge queue's wait, 0.10 of the provider's headroom, and 5 of
// the kills and of the approvals. A value moves where it moves by at least its step (ValueMoved).
func Steps() map[string]float64 { return maps.Clone(steps) }

// ValueMoved says whether value, the value of the series name now, moved against last, the value
// it is compared with (nil for none): where there is none, where one of the two is recorded and
// the other not, or where it moved by at least the series' step (Steps), a difference equal to the
// step included. A float's difference of a step is read with a margin of a billionth of the step,
// so a share of 0.35 against 0.30, whose difference a float holds as just under 0.05, moves by the
// step it reads as. admit writes a series' value in the record of changes where it moved so.
func ValueMoved(name string, value Value, last *Value) bool {
	switch {
	case last == nil, value.Recorded != last.Recorded:
		return true
	case !value.Recorded:
		return false
	}
	return math.Abs(value.Value-last.Value) >= steps[name]*(1-1e-9)
}

// SeriesMoved is the series-moved pass rule of one series, name, which decides whether a report
// of model requests or the start or end of a turn of a slot holder runs an admission pass: holds
// and value are what the series reads now, and lastHolds and last the hold and the value it is
// compared with, those of the last pass that moved it (last nil where no pass took a value of it,
// and lastHolds false where none took a hold). The series moved where its hold differs from
// lastHolds, or, for each series but the provider's headroom, where its value moved against last
// (ValueMoved). It compares with a pass and never with the state before the fact at the same
// moment, so a crossing that came with no event since that pass moves it. admit's signalsMoved
// compares with the record's newest entries of each series, which a pass writes where it moved
// the series so, and the replay of a recorded window, which keeps no record of changes, with the
// hold and the value its own passes took where they moved the series so.
func SeriesMoved(name string, holds bool, value Value, lastHolds bool, last *Value) bool {
	return holds != lastHolds || name != Provider && ValueMoved(name, value, last)
}

// DeadlineAt is the moment a project's deadline is kept at for a crossing at at: at rounded up to
// the microsecond, the daemon's store keeping no finer time. admit's commitDeadline states why, and
// the replay keeps its deadline at the same moment.
func DeadlineAt(at time.Time) time.Time {
	kept := at.Truncate(time.Microsecond)
	if kept.Before(at) {
		kept = kept.Add(time.Microsecond)
	}
	return kept
}

// upTo is how many of the moments ts, in order, are at or before at.
func upTo(ts []time.Time, at time.Time) int {
	return sort.Search(len(ts), func(i int) bool { return ts[i].After(at) })
}

// earlier is the earlier of a and b.
func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// WaitsOnDefault says whether an ask waits on the project's default assignee, which is the
// approvals signal's count of one ask: it waits on its asked_of person, else its issue's assignee,
// else the project's default assignee, and counts where that person is the default assignee. An
// empty default assignee is nobody, and no ask waits on it.
func WaitsOnDefault(askedOf, assignee, defaultAssignee string) bool {
	return defaultAssignee != "" && cmp.Or(askedOf, assignee, defaultAssignee) == defaultAssignee
}
