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
// MergedForward says that, inside the stretch, a merger of the issue was asked to merge the base
// forward onto a conflicting head. That is a conflict of the stretch itself. Conflict holds it,
// whatever the ending move names. A reading that finds no conflict in the ending move keeps this
// conflict.
type StretchEnd struct {
	Phase         Phase
	Opened        time.Time
	Move          window.PhaseMove
	Conflict      bool
	MergedForward bool
}

// StretchEnds is the end of each stretch of the issue's recorded work, oldest first: a stretch
// opens when the issue enters a phase past implementing (StretchPhase) and ends at the move
// that ends it (endsStretch); a hold inside it goes on with it, and a phase before testing
// breaks it. A stretch ended in a conflict where the move that ended it names one, or where a
// merger of the issue was asked inside it to merge the base forward onto a conflicting head,
// which the record holds as a conflict of its own. StretchEnd.MergedForward also holds that
// conflict apart from the ending move.
//
// The stretch the record's first move leaves opens at the start of the issue's first work
// segment, the moment its recorded work began; an issue the record holds no work segment of
// has no such stretch.
func StretchEnds(iss *window.Issue) []StretchEnd {
	entered := time.Time{}
	for _, segment := range iss.Timeline.Segments {
		if entered.IsZero() || segment.Start.Before(entered) {
			entered = segment.Start
		}
	}
	var out []StretchEnd
	if entered.IsZero() {
		return nil
	}
	moves := slices.Clone(iss.Timeline.Moves)
	slices.SortStableFunc(moves, func(a, b window.PhaseMove) int { return a.At.Compare(b.At) })
	open, in := time.Time{}, Phase("")
	for _, move := range moves {
		// A carried source observation establishes initial state, not work before
		// the first segment. It cannot end a stretch or move that segment's anchor.
		if move.At.Before(entered) {
			continue
		}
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
			forward := mergedForward(iss, open, move.At)
			out = append(out, StretchEnd{
				Phase: in, Opened: open, Move: move,
				Conflict: conflictMove(move) || forward, MergedForward: forward,
			})
			open = time.Time{}
		}
		entered = move.At
	}
	return out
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

// conflictMove says whether a conflict made the move: its trigger is the conflict trigger, or
// its cause is one a conflicting head makes (IsConflict).
func conflictMove(move window.PhaseMove) bool {
	return Trigger(move.Trigger) == TriggerConflict || IsConflict(move.Cause)
}

// endsStretch says whether the move ends the stretch the issue stood in: the merge that closes
// it, a move the conflict trigger or a conflicting head made, any move back, and a move into a
// phase outside the stretch's that is not a hold.
func endsStretch(move window.PhaseMove) bool {
	from, to := Phase(move.From), Phase(move.To)
	switch {
	case to == PhaseDone, conflictMove(move):
		return true
	case movesBack(from, to):
		return true
	}
	return !StretchPhase(to) && to != PhaseHeld
}

// mergedForward says whether a merger of the issue was asked to merge the base forward onto a
// conflicting head inside the stretch.
func mergedForward(iss *window.Issue, open, end time.Time) bool {
	return slices.ContainsFunc(iss.Timeline.MergeForwards, func(round window.MergeForwardRound) bool {
		return round.Phase == string(PhaseMerging) && round.Start.After(open) && !round.Start.After(end)
	})
}

// buildStretchReads gives a window whose log holds no read of a pull request's merge state one
// read at the end of each stretch of each issue's recorded work (StretchEnds): the pull request
// the issue's work stood on there, the head it stood on at that moment and the commit its own base
// branch stood at (window.Repository.BranchOf). Its answer is conflicting only where the ending
// move's trigger or cause names a conflict. A release that told red checks and a conflicting head
// no better apart wrote one cause for both. For that cause, the answer is a guess from the cause.
// The simulator checks that guess against git's verdict of the read's own head at the base that
// the read names. An earlier forward merge remains a historical conflict for fitting
// (StretchEnd.MergedForward), not the outcome of a successful endpoint.
// Each read is marked Built so a run counts it apart from the daemon's own reads (R2).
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
			answer := window.MergeableMergeable
			if conflictMove(end.Move) {
				answer = window.MergeableConflicting
			}
			base := repo.BranchOf(pull)
			iss.Timeline.MergeStateReads = append(iss.Timeline.MergeStateReads, window.MergeStateRead{
				At: end.Move.At, Repo: iss.Repo, PullRequest: pull.Number,
				HeadSHA: pull.HeadAt(end.Move.At), Base: base,
				BaseSHA: repo.BaseSHA(repo.BaseAt(base, end.Move.At)), Mergeable: answer, Built: true,
			})
		}
	}
}
