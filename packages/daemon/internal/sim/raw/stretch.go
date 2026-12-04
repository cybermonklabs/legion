package raw

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the stretches of an issue's recorded work in which its pull request stood on
// a head that could conflict with its base, which three readings of a window take: the reader
// builds a read of a merge state at the end of each of them for a window whose log holds no
// read of its own (buildStretchReads), the simulator fits its conflict model on the same
// stretches (its WindowStretches), and the collector merges the head standing at each of those
// ends with the commits of the base branch.

// StretchEnd is the end of one stretch of an issue's recorded work: the phase the stretch stood
// in, the moment it opened, the move that ended it, and whether it ended in a conflict.
type StretchEnd struct {
	Phase    Phase
	Opened   time.Time
	Move     window.PhaseMove
	Conflict bool
}

// StretchFacts is what the stretches of one issue's recorded work rest on, which two readings
// take from two records: a reading that holds a window's issue takes them from the issue
// (StretchEnds), and a collector, which holds the daemon's lines and no window, from the lines
// (StretchWork). Moves is the issue's phase moves, Began the moment its recorded work began,
// which opens the stretch the record's first move leaves, and Forwards the rounds in which a
// merger of the issue was asked to merge the base forward onto a conflicting head.
type StretchFacts struct {
	Moves    []window.PhaseMove
	Began    time.Time
	Forwards []window.MergeForwardRound
}

// StretchEnds is the end of each stretch of the issue's recorded work, oldest first (Ends),
// over the facts the window's issue holds: its phase moves, the rounds in which a merger was
// asked to merge the base forward, and the start of its first work segment, the moment its
// recorded work began.
func StretchEnds(iss *window.Issue) []StretchEnd {
	facts := StretchFacts{Moves: iss.Timeline.Moves, Forwards: iss.Timeline.MergeForwards}
	for _, segment := range iss.Timeline.Segments {
		if facts.Began.IsZero() || segment.Start.Before(facts.Began) {
			facts.Began = segment.Start
		}
	}
	return facts.Ends()
}

// Ends is the end of each stretch of the issue's recorded work, oldest first: a stretch opens
// when the issue enters a phase past implementing (StretchPhase) and ends at the move that
// ends it (endsStretch); a hold inside it goes on with it, and a phase before testing breaks
// it. A stretch ended in a conflict where the move that ended it names one, or where a merger
// of the issue was asked inside it to merge the base forward onto a conflicting head, which the
// record holds as a conflict of its own.
func (f StretchFacts) Ends() []StretchEnd {
	moves := slices.Clone(f.Moves)
	slices.SortStableFunc(moves, func(a, b window.PhaseMove) int { return a.At.Compare(b.At) })
	entered := f.Began
	var out []StretchEnd
	open, in := time.Time{}, Phase("")
	for _, move := range moves {
		from := Phase(move.From)
		switch {
		case StretchPhase(from):
			if open.IsZero() {
				open = entered
			}
			in = from
		case from != PhaseHeld:
			open = time.Time{}
		}
		if !open.IsZero() && endsStretch(move) {
			out = append(out, StretchEnd{
				Phase: in, Opened: open, Move: move,
				Conflict: Trigger(move.Trigger) == TriggerConflict || IsConflict(move.Cause) ||
					f.mergedForward(open, move.At),
			})
			open = time.Time{}
		}
		entered = move.At
	}
	return out
}

// StretchWork is the facts the stretches of each issue's recorded work rest on, by the issue's
// key, as the daemon's own lines give them. A collector holds the lines and no window: it keeps
// each line it reads here (Keep) and reads an issue's stretch ends from them (Ends), which a
// reading that holds the window's issues reads from the issue itself (StretchEnds), so that
// both name one set of stretches and the heads standing at their ends are the same heads.
type StretchWork map[string]*StretchFacts

// Keep adds to the work what one of the daemon's lines names: the phase move a line of a phase
// change records, as the reader's trace records it, and the round a merge forward asked for
// opens and the one that landed ends. A line that names neither leaves the work as it stands.
func (w StretchWork) Keep(line LogLine) {
	switch l := line.(type) {
	case PhaseChanged:
		// A line whose two phases fold into one marks a pull request ready to merge; it moves
		// no phase, and the reader records no move of it.
		from, to := foldPhase(l.From), foldPhase(l.To)
		if from == to {
			return
		}
		move := window.PhaseMove{At: l.Time, From: string(from), To: string(to),
			RecordedFrom: string(l.From), RecordedTo: string(l.To), Trigger: string(l.Trigger)}
		// The reader tells a move back out of a merge queue drop from a send-back by the drops
		// of the visit the move leaves, which no line of its own gives. The two are moves back
		// alike, and a stretch ends at either.
		if cause, held := causeOf(l.Trigger, from, to, ""); held {
			move.Cause = cause
		}
		facts := w.of(l.Issue)
		facts.Moves = append(facts.Moves, move)
	case MergeForwardAsked:
		facts := w.of(l.Issue)
		if n := len(facts.Forwards); n == 0 || !facts.Forwards[n-1].End.IsZero() {
			facts.Forwards = append(facts.Forwards, window.MergeForwardRound{Start: l.Time, Phase: string(l.Phase)})
		}
	case MergeForwardLanded:
		facts := w.of(l.Issue)
		if n := len(facts.Forwards); n > 0 && facts.Forwards[n-1].End.IsZero() {
			facts.Forwards[n-1].End = l.Time
		}
	}
}

// of is the issue's facts, empty ones where no line has named it yet.
func (w StretchWork) of(key string) *StretchFacts {
	facts, held := w[key]
	if !held {
		facts = &StretchFacts{}
		w[key] = facts
	}
	return facts
}

// Ends is the end of each stretch of the issue's recorded work the lines give, with began as
// the moment that work began. A reading that holds the window's issue opens the stretch the
// record's first move leaves at the start of the issue's first work segment, which rests on
// facts no single line gives; a collection opens it at the start of its inputs' reach, before
// every line it read. The moment a stretch opened at tells a merge forward inside it from one
// before it and nothing else, so both namings end the same stretches, save that an issue whose
// record holds no work segment at all, which the reader opens no stretch of before its first
// move, has that one end named here too.
func (w StretchWork) Ends(key string, began time.Time) []StretchEnd {
	facts, held := w[key]
	if !held {
		return nil
	}
	of := *facts
	of.Began = began
	return of.Ends()
}

// StretchPhase says whether a stretch can end in p: a phase after implementing, in which an
// issue's pull request stands on a head that can conflict with its base.
func StretchPhase(p Phase) bool {
	return slices.Index(phaseOrder, p) > slices.Index(phaseOrder, PhaseImplementing)
}

// IsConflict says whether a send-back's cause is one a conflicting head makes: a conflict, and
// the red checks a release that told the two apart no better wrote for one.
func IsConflict(cause string) bool {
	return cause == CauseConflict || cause == CauseRedChecksOrConflict
}

// endsStretch says whether the move ends the stretch the issue stood in: the merge that closes
// it, a move the conflict trigger or a conflicting head made, any move back, and a move into a
// phase outside the stretch's that is not a hold.
func endsStretch(move window.PhaseMove) bool {
	from, to := Phase(move.From), Phase(move.To)
	switch {
	case to == PhaseDone, Trigger(move.Trigger) == TriggerConflict, IsConflict(move.Cause):
		return true
	case movesBack(from, to):
		return true
	}
	return !StretchPhase(to) && to != PhaseHeld
}

// mergedForward says whether a merger of the issue was asked to merge the base forward onto a
// conflicting head inside the stretch.
func (f StretchFacts) mergedForward(open, end time.Time) bool {
	return slices.ContainsFunc(f.Forwards, func(round window.MergeForwardRound) bool {
		return round.Phase == string(PhaseMerging) && round.Start.After(open) && !round.Start.After(end)
	})
}

// The words the reader writes a built read's answer with, which are GitHub's own: a stretch
// that ended in a conflict is a head GitHub could not merge, and every other stretch ended on
// a head it could.
const (
	mergeableConflicting = "CONFLICTING"
	mergeableMergeable   = "MERGEABLE"
)

// buildStretchReads gives a window whose log holds no read of a pull request's merge state one
// read at the end of each stretch of each issue's recorded work (StretchEnds): the pull request
// the issue's work stood on there, the head it stood on at that moment and the commit its base
// branch stood at, answered conflicting where the stretch ended in a conflict. Each is marked
// as a read the reader built, so a run counts the decisions it answers apart from those of the
// daemon's own reads (R2).
//
// A window whose log holds one read holds the daemon's reads of every state it read, and the
// reader builds none: the record answers those reads itself.
func buildStretchReads(w *window.Window) {
	for _, iss := range w.Issues {
		if len(iss.Timeline.MergeStateReads) > 0 {
			return
		}
	}
	for _, iss := range w.Issues {
		repo := w.Repositories[iss.Repo]
		for _, end := range StretchEnds(iss) {
			pull := repo.PullAt(iss.Key, end.Move.At)
			if pull == nil {
				continue
			}
			answer := mergeableMergeable
			if end.Conflict {
				answer = mergeableConflicting
			}
			iss.Timeline.MergeStateReads = append(iss.Timeline.MergeStateReads, window.MergeStateRead{
				At: end.Move.At, Repo: iss.Repo, PullRequest: pull.Number,
				HeadSHA: pull.HeadAt(end.Move.At), Base: repo.BaseBranch,
				BaseSHA: repo.BaseSHA(repo.BaseAt(end.Move.At)), Mergeable: answer, Built: true,
			})
		}
	}
}
