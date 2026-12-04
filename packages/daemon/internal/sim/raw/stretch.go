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

// StretchEnds is the end of each stretch of the issue's recorded work, oldest first: a stretch
// opens when the issue enters a phase past implementing (StretchPhase) and ends at the move
// that ends it (endsStretch); a hold inside it goes on with it, and a phase before testing
// breaks it. A stretch ended in a conflict where the move that ended it names one, or where a
// merger of the issue was asked inside it to merge the base forward onto a conflicting head,
// which the record holds as a conflict of its own.
//
// The stretch the record's first move leaves opens at the start of the issue's first work
// segment, the moment its recorded work began; an issue the record holds no work segment of
// has no such stretch.
func StretchEnds(iss *window.Issue) []StretchEnd {
	moves := slices.Clone(iss.Timeline.Moves)
	slices.SortStableFunc(moves, func(a, b window.PhaseMove) int { return a.At.Compare(b.At) })
	entered := time.Time{}
	for _, segment := range iss.Timeline.Segments {
		if entered.IsZero() || segment.Start.Before(entered) {
			entered = segment.Start
		}
	}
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
					mergedForward(iss, open, move.At),
			})
			open = time.Time{}
		}
		entered = move.At
	}
	return out
}

// StretchEndsOfLines is the end of each stretch of each issue's recorded work, by the issue's
// key, read from the daemon's own lines: the trace a window is built from runs over them, and
// its moves, its work segments and its merge forward rounds are read as StretchEnds reads a
// window's issue, so a collector that holds the lines and no window names the stretches the
// reader of its raw directory will name, and so the same heads (buildStretchReads).
//
// It takes the lines alone. The trace a window is built from reads the issues' Dispatch events
// beside them, which bear on an issue's work segments and so on the moment its recorded work
// began, and on nothing else the stretches rest on: its phase moves and its merge forward
// rounds are the lines' own.
//
// A part of the window no `legion daemon started` line of the lines stands at, which the reader
// of a raw directory refuses, leaves the stretches read under the rule of the daemon's main
// release, which moves no phase move of theirs.
func StretchEndsOfLines(manifest RawManifest, lines []LogLine) map[string][]StretchEnd {
	parts, err := resolveParts(manifest, lines)
	if err != nil {
		parts = nil
	}
	trace := buildTrace(manifest, parts, lines, nil)
	ends := make(map[string][]StretchEnd, len(trace.issues))
	for key, traced := range trace.issues {
		iss := &window.Issue{Key: key}
		iss.Timeline.Moves, iss.Timeline.Segments = issueWork(traced)
		iss.Timeline.MergeForwards = traced.mergeForwards
		if of := StretchEnds(iss); len(of) > 0 {
			ends[key] = of
		}
	}
	return ends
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
func mergedForward(iss *window.Issue, open, end time.Time) bool {
	return slices.ContainsFunc(iss.Timeline.MergeForwards, func(round window.MergeForwardRound) bool {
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
