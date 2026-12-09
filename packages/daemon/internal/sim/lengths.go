package sim

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the hook the spec's R5 needs: where a run takes each length and each outcome
// of the work from. A run of a recorded window takes them from that window's own record (R2).
// A forecast of a held-out window takes every one of them from models fitted on the other
// windows, each send-back and the rework it adds among them, and reads from the held-out window
// only its arrivals with their priorities and ranks, its dependencies, its queues' entries of
// other projects and the forward phases of each issue's work (dropRounds). The models
// themselves are fitted in internal/sim/fit, which this package does not import: a run is given
// one value that answers each draw (Options.Lengths).

// Drawn is one kind of value a run takes from the models in place of the record. A run's output
// names each kind it drew from, with where the lengths came from and how many draws it made
// (Report.Distributions).
type Drawn string

const (
	// DrawnSegment is one work segment: its length and its turns.
	DrawnSegment Drawn = "a work segment's length and turns"
	// DrawnSendBack is the send-back that follows a work segment, and its cause.
	DrawnSendBack Drawn = "a send-back and its cause"
	// DrawnStay is one stay of a pull request in a merge queue, with its outcome, which a
	// merge rule that keeps the record's own exits reads.
	DrawnStay Drawn = "a stay in a merge queue and its outcome"
	// DrawnGroupRun is the run of one group a merge queue built: how long it ran and whether
	// its checks failed.
	DrawnGroupRun Drawn = "a merge group's run and its result"
	// DrawnRemoval is the cause a merge queue removed a pull request by.
	DrawnRemoval Drawn = "the cause of a removal from a merge queue"
	// DrawnReEnter is the time a pull request a queue removed takes to enter it again.
	DrawnReEnter Drawn = "the time a removed pull request takes to enter the queue again"
	// DrawnAnswer is the time a person takes to answer an ask.
	DrawnAnswer Drawn = "the time a person takes to answer"
	// DrawnConflictLoop is the conflict loop a decision of R2 adds to an issue's work.
	DrawnConflictLoop Drawn = "the conflict loop a decision adds"
)

// Work is one work segment a run takes from the models in place of the record's: its length,
// and the stretches of it a worker of the issue was in a turn, each by its offset from the
// segment's start, in time order and apart from one another (Stretches).
type Work struct {
	Length time.Duration
	Turns  []TurnSpan
}

// TurnSpan is one stretch of a work segment in which a worker of the issue was in a turn: from
// the offset At from the segment's start, for For.
type TurnSpan struct {
	At  Duration `json:"at"`
	For Duration `json:"for"`
}

// end is the offset at which the stretch ends.
func (s TurnSpan) end() time.Duration { return time.Duration(s.At + s.For) }

// TurnsIn is each turn of turns that runs inside [from, to), cut to that span, by its offset
// from from and in the order the turns start: the turns of a work segment of the record, whose
// segment runs from from to to. A turn the record never ended runs to to. A caller sets aside
// first a segment that a turn whose end the record cannot show may reach (UnknownTurnIn).
func TurnsIn(turns []window.Turn, from, to time.Time) []TurnSpan {
	var out []TurnSpan
	for _, turn := range turns {
		start, end := maxTime(turn.Start, from), turn.End
		if end.IsZero() || end.After(to) {
			end = to
		}
		if !end.After(start) {
			continue
		}
		out = append(out, TurnSpan{At: Duration(start.Sub(from)), For: Duration(end.Sub(start))})
	}
	slices.SortStableFunc(out, func(a, b TurnSpan) int { return cmp.Compare(a.At, b.At) })
	return out
}

// UnknownTurnIn is the first turn of turns whose end the record cannot show (Turn.EndUnknown) and
// that may stand inside [from, to): it starts before to, and its end may fall anywhere after its
// start. nil where no such turn may stand there. What needs the turns of that span needs its end.
func UnknownTurnIn(turns []window.Turn, from, to time.Time) *window.Turn {
	if !to.After(from) {
		return nil
	}
	for at := range turns {
		if turns[at].EndUnknown && turns[at].Start.Before(to) {
			return &turns[at]
		}
	}
	return nil
}

// unknownTurnInput is the input a reader of turn's length or end refuses under, or withholds a
// measure under: the turn whose end the record cannot show, by its issue, its role and its start.
func unknownTurnInput(key string, turn *window.Turn, needs string) window.UnreadableInput {
	return window.UnreadableInput{Kind: window.TurnEndInput, Subject: key, Reason: "unknown-turn-end",
		Detail: fmt.Sprintf("the %s turn from %s has no end the record shows, and %s needs it", turn.Role,
			turn.Start.Format(time.RFC3339Nano), needs)}
}

// Stretches is the stretches the turns cover, in time order, each apart from the next: two
// turns that overlap or meet are one stretch in a turn, which is all the measures read of them
// (Stand.InTurn). The turns stand in the order they start, as TurnsIn gives them.
func Stretches(turns []TurnSpan) []TurnSpan {
	var out []TurnSpan
	for _, turn := range turns {
		if last := len(out) - 1; last >= 0 && time.Duration(turn.At) <= out[last].end() {
			if turn.end() > out[last].end() {
				out[last].For = Duration(turn.end()) - out[last].At
			}
			continue
		}
		out = append(out, turn)
	}
	return out
}

// stretchesIn is the stretches of stretches that fall inside [from, to), cut to that span, by
// their offsets from from: the stretches in a turn of a work segment of the record that runs
// from from to to, read from the stretches of the issue's whole record (recordedTurns), which
// stand in time order and apart from one another.
func stretchesIn(stretches []window.Span, from, to time.Time) []TurnSpan {
	first, _ := slices.BinarySearchFunc(stretches, from, func(s window.Span, at time.Time) int {
		if s.To.After(at) {
			return 1
		}
		return -1
	})
	var out []TurnSpan
	for _, stretch := range stretches[first:] {
		if !stretch.From.Before(to) {
			break
		}
		start, end := maxTime(stretch.From, from), minTime(stretch.To, to)
		out = append(out, TurnSpan{At: Duration(start.Sub(from)), For: Duration(end.Sub(start))})
	}
	return out
}

// recordedTurns is the stretches the record shows a worker of in in a turn, in time order and
// apart from one another (Stretches), a turn the record never ended running to end. A turn whose
// end the record cannot show is none of them: each piece it may reach refuses (stagesOf).
func recordedTurns(in *window.Issue, end time.Time) []window.Span {
	spans := make([]window.Span, 0, len(in.Timeline.Turns))
	for _, turn := range in.Timeline.Turns {
		if turn.EndUnknown {
			continue
		}
		if to := orEnd(turn.End, end); to.After(turn.Start) {
			spans = append(spans, window.Span{From: turn.Start, To: to})
		}
	}
	slices.SortFunc(spans, func(a, b window.Span) int { return a.From.Compare(b.From) })
	out := spans[:0]
	for _, span := range spans {
		if last := len(out) - 1; last >= 0 && !span.From.After(out[last].To) {
			out[last].To = maxTime(out[last].To, span.To)
			continue
		}
		out = append(out, span)
	}
	return out
}

// Lengths is where a run takes each length and each outcome of the work from, in place of the
// record: the models R5's forecast fits on the other windows. A run that is given none keeps
// the record's own (Options.Lengths).
//
// Every method answers, whatever the models hold: a forecast that fell back on the held-out
// window for a phase or a repository its models say nothing of would read that window's own
// lengths, which R5 forbids. A model with nothing to draw from answers the zero value.
type Lengths interface {
	// Segment is one work segment of the phase in: one segment of that phase the models were
	// fitted on, taken whole, its length and its turns with it. The models hold each phase's
	// segments by their outcome too, and a reader of a fit sees each such group; a draw of a
	// phase is a draw over all of them, since the outcome of the work a forecast is about to
	// run is itself an outcome the models give.
	Segment(in phase.Phase, draw *rand.Rand) Work
	// SendBack is the cause of the send-back that follows a work segment of the phase in, ""
	// where none follows it, and the phase it moves the work back to, "" where the models
	// hold no move of that cause.
	SendBack(in phase.Phase, draw *rand.Rand) (cause string, to phase.Phase)
	// Stay is how long a pull request of the repository repo stays in its merge queue and
	// whether the stay ends in a merge, which a merge rule that keeps the record's own exits
	// reads. other says the pull request belongs to another project, whose entries are
	// fitted apart.
	Stay(repo string, other bool, draw *rand.Rand) (stays time.Duration, merged bool)
	// GroupRun is how long one group of the repository's merge queue runs and whether its
	// checks fail, which a merge rule that builds groups reads (Queue.Run).
	GroupRun(repo string, draw *rand.Rand) (runs time.Duration, failed bool)
	// Removal is the cause a merge queue of repo removed a pull request by.
	Removal(repo string, draw *rand.Rand) string
	// ReEnter is how long a pull request that the merge queue of repo removed waits before it
	// enters that queue again.
	ReEnter(repo string, draw *rand.Rand) time.Duration
	// Answer is how long a person takes to answer an ask.
	Answer(draw *rand.Rand) time.Duration
	// From says where the lengths of one kind of draw came from, as a run's output names a
	// distribution it drew from (Distribution.From).
	From(kind Drawn) string
}
