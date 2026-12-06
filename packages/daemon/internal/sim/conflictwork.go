package sim

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds what a conflict decision of the spec's R2 does to an issue's work, and the
// fields of the rule that shape work rather than slots.
//
// A decision that differs from the record moves the work: a clean answer where the record held
// a conflict drops the loop the record shows, and a conflict where the record held none adds a
// loop drawn from the fitted conflict loops. The rule's conflict path says which phase the
// rework is of, and so whether the issue holds one of the cap's slots while it runs; the
// rule's conflictDefersForRound says whether a conflict in testing or reviewing waits for the
// round. The other two fields act on the moves the record shows, and only where the run's rule
// differs from the rule that record was written under: an open child holding the end of an
// acceptance, and a close opening the retro after it rather than before the merge.

// recordedRules is the rule of each part of w, by the name the part gives it, read from the
// registry a run picks its own rules from (Options.registry). A name that registry has no
// admission rule of, or one whose rule is a caller's own rather than the simulator's, is left
// out: the loop then finds no recorded choice to compare its own with, and leaves the
// record's moves as they are.
func recordedRules(w window.Window, registry *Registry) map[string]slotRule {
	rules := map[string]slotRule{}
	for _, part := range w.Parts {
		if part.Rule == "" {
			continue
		}
		if _, read := rules[part.Rule]; read {
			continue
		}
		picked, err := Pick[AdmissionRule](registry, Admission, part.Rule)
		if err != nil {
			continue
		}
		if rule, own := picked.(slotRule); own {
			rules[part.Rule] = rule
		}
	}
	return rules
}

// recordedAt is the rule the record of the window was written under at at: the rule of the
// part that holds at, and the rule of the window's one part where no part holds it, so that a
// moment the run reaches outside every part still reads the rule its record was written under.
func (r *run) recordedAt(at time.Time) (slotRule, bool) {
	var only slotRule
	found := 0
	for _, part := range r.w.Parts {
		rule, held := r.recorded[part.Rule]
		if !held {
			continue
		}
		if !at.Before(part.From) && (part.To.IsZero() || at.Before(part.To)) {
			return rule, true
		}
		only, found = rule, found+1
	}
	return only, found == 1
}

// shapeWork puts the choices of the run's rule that shape recorded work into the work the run
// will run, where the record was written under a rule that made another choice: a close that
// opens the retro after it, and a last step that starts the merge with the retro beside it
// (#6689), each move each retro of a stage off the path to the merge, past the work that follows
// it, and a rule that does not make a choice the record was written under moves the retro back
// before the merge. The pieces from the first one moved run back to back from its own moment,
// since the record's own gaps between them are of the order the record ran. A stage whose work
// began before the window's start keeps the order the record ran it in: the run enters it at
// the place the record shows it at there (run.enter).
func (r *run) shapeWork() {
	if !r.shaped {
		return
	}
	for _, key := range r.keys {
		iss := r.issues[key]
		for _, stage := range iss.stages {
			if stage.recBase.Before(r.w.From) && len(iss.in.Timeline.Segments) > 0 {
				continue
			}
			recorded, known := r.recordedAt(stage.recBase)
			if !known {
				continue
			}
			if recorded.retroAfterClose != r.rule.retroAfterClose {
				moveRetro(stage, r.rule.retroAfterClose)
			}
			if recorded.retroBesideMerge != r.rule.retroBesideMerge {
				moveRetro(stage, r.rule.retroBesideMerge)
			}
		}
	}
}

// moveRetro orders each retro of the stage after the work that follows it where after says so,
// and where it does not, back past the work before it to just after the merging that stands
// before it, or to the stage's start where none does. Each retro moves once. Where after says
// so, the retros keep their own order among themselves; where it does not, each retro moved
// goes in at the same place as the ones moved before it, ahead of them, so the retros moved
// past the same work stand in the reverse of their order: [merging, X, R1, R2] becomes
// [merging, R2, R1, X]. It then lays the pieces from the first place that changed back to back,
// from the moment the record gave that place: each piece keeps its own length, and its recorded
// span, and the facts of the issue's work that fall inside that span, move with it, so that a
// fact of the work is placed where the work now runs (run.placeMarks).
func moveRetro(stage *stage, after bool) {
	was := slices.Clone(stage.pieces)
	first := -1
	if after {
		// Every retro goes past the work that follows it: the work of the other phases keeps
		// its order and the retros follow it in theirs. The first place that changes is the
		// first retro with work of another phase after it.
		rest := make([]piece, 0, len(stage.pieces))
		var retros []piece
		for at, each := range stage.pieces {
			if each.phase == phase.Retro {
				retros = append(retros, each)
				continue
			}
			if first < 0 && len(retros) > 0 {
				first = at - len(retros)
			}
			rest = append(rest, each)
		}
		stage.pieces = append(rest, retros...)
	} else {
		for at := 0; at < len(stage.pieces); at++ {
			if stage.pieces[at].phase != phase.Retro {
				continue
			}
			to := at
			for to > 0 && stage.pieces[to-1].phase != phase.Merging {
				to--
			}
			if to == at {
				continue
			}
			retro := stage.pieces[at]
			stage.pieces = slices.Delete(stage.pieces, at, at+1)
			stage.pieces = slices.Insert(stage.pieces, to, retro)
			if first < 0 || to < first {
				first = to
			}
		}
	}
	if first < 0 {
		return
	}
	relayStage(stage, was, first)
}

// relayStage lays the stage's pieces from the place first back to back, from the moment and
// the offset the record gave that place: each piece keeps its length and takes a recorded span
// of its own length there, and each fact of the work the piece's old span held moves with it.
func relayStage(stage *stage, was []piece, first int) {
	moment, due := was[first].recStart, was[first].due
	moved := make(map[time.Time]time.Duration, len(stage.marks))
	for at := first; at < len(stage.pieces); at++ {
		each := &stage.pieces[at]
		for _, mark := range stage.marks {
			if !mark.rec.Before(each.recStart) && mark.rec.Before(each.recEnd) {
				moved[mark.rec] = moment.Sub(each.recStart)
			}
		}
		each.recStart, each.recEnd, each.due = moment, moment.Add(each.length), due
		moment, due = each.recEnd, due+each.length
	}
	for at := range stage.marks {
		if shift, holds := moved[stage.marks[at].rec]; holds {
			stage.marks[at].rec = stage.marks[at].rec.Add(shift)
		}
	}
}

// holdsAcceptance says whether the run's rule holds the end of the piece: an acceptance whose
// issue has an open child, under a rule that says an open child holds the issue's acceptance
// where the record was written under one that let it end. A record written under a rule that
// held it already shows the hold in its own lengths, which the run keeps.
func (r *run) holdsAcceptance(iss *issueRun, running piece) bool {
	if !r.shaped || !r.rule.openChildHoldsAcceptance || running.phase != phase.Accepting {
		return false
	}
	if recorded, known := r.recordedAt(running.recStart); !known || recorded.openChildHoldsAcceptance {
		return false
	}
	return r.hasOpenChild(iss)
}

// hasOpenChild says whether a child of the issue stands open at the run's moment, by the
// parent links standing then and the one reading of an open child (run.childOpen).
func (r *run) hasOpenChild(iss *issueRun) bool {
	for _, link := range r.children[iss.key] {
		child, held := r.issues[link.child]
		if !standing(link.from, link.to, r.now) || !held {
			continue
		}
		if r.childOpen(child) {
			return true
		}
	}
	return false
}

// endHeldPieces ends the piece of each issue whose end a rule held and holds no longer, which
// a pass reads before it decides: the acceptance of an issue whose last open child has closed.
func (r *run) endHeldPieces() {
	// An issue has an end held only while it is active, and the walk reads the set as it
	// stands at each issue, as the walk of the active issues does.
	for iss := range r.each(r.heldEnds) {
		if iss.heldEnd && !r.holdsAcceptance(iss, iss.current().pieces[iss.piece]) {
			r.endPiece(iss)
		}
	}
}

// addConflictLoop adds to the issue's work the conflict loop a decision of R2 found where the
// work the issue stands to run holds none. The work the decision stands on is the piece under
// way, and the piece that ended before it for a decision the issue runs nothing at (the read
// of a merge state at the end of a stretch is the read that ended it): a conflict loop that
// piece's send-back already holds is the loop the record shows, which the run runs as it
// stands. Under a rule that lets a conflict in testing or reviewing wait for the round, a loop
// of a round under way waits for its end (endPiece); every other loop is added at once, which
// ends the work under way where the rule moves the issue back.
func (r *run) addConflictLoop(iss *issueRun) bool {
	stage := iss.current()
	if stage == nil {
		return false
	}
	place := iss.piece
	if !iss.running {
		place--
	}
	if place < 0 || place >= len(stage.pieces) {
		return false
	}
	if raw.IsConflict(stage.pieces[place].back) || iss.deferred {
		return false
	}
	if iss.running && r.defersRound(stage.pieces[place].phase) {
		iss.deferred = true
		return false
	}
	return r.placeConflictLoop(iss, r.now)
}

// defersRound says whether the run's rule leaves a round in the phase in to go on at a
// conflicting head rather than acting on it at once.
func (r *run) defersRound(in phase.Phase) bool {
	return r.shaped && r.rule.conflictDefersForRound && (in == phase.Testing || in == phase.Reviewing)
}

// placeConflictLoop puts a drawn conflict loop into the issue's work at at: the rework the loop
// took, each segment of the phase the rule's conflict path names, and the segment the issue
// returned in, of the phase it stood in. A path that moves the issue back opens a round of the
// send-back loop with its own cause, which the measures of R4 count; a path that keeps the
// phase and merges the base forward opens none, as the record of such a release holds none.
func (r *run) placeConflictLoop(iss *issueRun, at time.Time) bool {
	stage := iss.current()
	if stage == nil || (len(r.loops) == 0 && (r.ownLoops || r.lengths == nil)) {
		return false
	}
	// The read of a merge state the issue's work placed belongs to the piece under way, and
	// one placed between two pieces to the piece that ended before it.
	place := iss.piece
	if !iss.running {
		place--
	}
	if place < 0 || place >= len(stage.pieces) {
		return false
	}
	in := stage.pieces[place].phase
	rework, cause := in, ""
	if r.shaped {
		rework, cause = r.conflictPath(in)
	}
	loop := r.drawLoop(rework, in)
	r.drew[DrawnConflictLoop]++
	due := at.Sub(iss.base)
	added := make([]piece, 0, loop.Turns())
	for _, length := range loop.Rework {
		added = append(added, loopPiece(rework, stage.pieces[place].recEnd, time.Duration(length), due))
		due += time.Duration(length)
	}
	added = append(added, loopPiece(in, stage.pieces[place].recEnd, time.Duration(loop.Return), due))
	// The piece under way ends in the loop's return: the approval or the merge the record shows
	// at its end comes at the end of that return.
	if iss.running {
		ended := &stage.pieces[place]
		added[len(added)-1].approved, added[len(added)-1].merged = ended.approved, ended.merged
		ended.approved, ended.merged = false, false
	}
	stage.pieces = slices.Insert(stage.pieces, place+1, added...)

	switch {
	case cause == "":
	case iss.running:
		stage.pieces[place].back, stage.pieces[place].backFrom = cause, in
	default:
		r.openRound(iss, piece{back: cause, backFrom: in})
	}
	if iss.running {
		r.endPiece(iss)
		return true
	}
	r.nextPiece(iss)
	return true
}

// drawLoop is the conflict loop a decision adds, of rework in the phase rework and a return in
// the phase in: one of the loops the run draws from, or, where it was given an empty pool —
// models fitted on windows that hold no whole conflict loop — a loop of one segment of rework
// and one of return, each a length the models give a segment of its phase. That is what the
// models answer wherever they hold nothing of a kind of their own: a draw from a wider pool of
// the same models (Lengths.Segment of a phase they hold no segment of), never from the window
// the run is of.
func (r *run) drawLoop(rework, in phase.Phase) ConflictLoop {
	draw := r.draws.of(DrawLoop)
	if len(r.loops) > 0 {
		return r.loops[draw.IntN(len(r.loops))]
	}
	return ConflictLoop{
		Rework: []Duration{Duration(r.lengths.Segment(rework, draw).Length)},
		Return: Duration(r.lengths.Segment(in, draw).Length),
	}
}

// loopPiece is one work segment of a conflict loop a decision added: it is of no recorded
// moment of its own, so the facts of the issue's work that the record places by their moments
// fall in none of it. A loop holds the lengths of its segments alone, so a worker of the issue
// is in a turn from the piece's start to its end (assumption 29).
func loopPiece(in phase.Phase, rec time.Time, length, due time.Duration) piece {
	return piece{
		phase: in, recStart: rec, recEnd: rec, length: length, due: due,
		turns: []TurnSpan{{For: Duration(length)}},
	}
}

// conflictPath is the phase the rework of a conflict loop is of under the run's rule, and the
// cause of the send-back that opens it, "" for a path that moves the issue to no other phase.
func (r *run) conflictPath(in phase.Phase) (phase.Phase, string) {
	switch r.rule.conflict {
	case conflictMovesBack:
		return phase.Implementing, raw.CauseConflict
	case conflictChecksRed:
		return phase.Implementing, raw.CauseRedChecksOrConflict
	}
	return in, ""
}

// dropConflictLoop takes out of the issue's work the conflict loop the record shows at the read
// a decision of R2 answered clean: the send-back the record holds, the rework it caused, the
// segment the issue returned in, and the round the send-back opened in this instant, which the
// run runs none of (dropRound).
func (r *run) dropConflictLoop(iss *issueRun) bool {
	stage := iss.current()
	if stage == nil {
		return false
	}
	place := iss.piece
	if !iss.running {
		place--
	}
	if place < 0 || place >= len(stage.pieces) {
		return false
	}
	sent := &stage.pieces[place]
	if !raw.IsConflict(sent.back) {
		return false
	}
	in := sent.backFrom
	sent.back, sent.backFrom = "", ""
	r.dropRound(iss, in)
	last := place + 1
	for last < len(stage.pieces) && stage.pieces[last].phase != in {
		last++
	}
	if last < len(stage.pieces) {
		last++
	}
	if last <= place+1 {
		return true
	}
	// The sent piece is the forward visit again, and ends in what the return the record shows
	// ended in; a piece already ended takes that end now.
	if returned := stage.pieces[last-1]; last-1 > place && returned.phase == in {
		sent.approved, sent.merged = returned.approved, returned.merged
		if !iss.running {
			r.bindAt(iss, *sent)
		}
	}
	stage.pieces = slices.Delete(stage.pieces, place+1, last)
	r.touch(iss)
	switch {
	case iss.running:
	case iss.piece < len(stage.pieces):
		r.nextPiece(iss)
	default:
		r.leaveIfOver(iss)
	}
	return true
}
