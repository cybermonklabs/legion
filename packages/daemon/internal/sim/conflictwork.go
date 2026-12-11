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
// round. The remaining choices act on the moves the record shows, and only where the run's
// rule differs from the rule that record was written under: open children holding the end of
// acceptance, a close opening the retro after it, and the retro running beside the merge.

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
	return recordedRuleAt(r.w, r.recorded, at)
}

// recordedRuleAt shares the part selection between a run's work shaping and a record's
// demand reading, including the single-known-part fallback outside the parts.
func recordedRuleAt(w window.Window, rules map[string]slotRule, at time.Time) (slotRule, bool) {
	var only slotRule
	found := 0
	for _, part := range w.Parts {
		rule, held := rules[part.Rule]
		if !at.Before(part.From) && (part.To.IsZero() || at.Before(part.To)) {
			return rule, held
		}
		if !held {
			continue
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
// before the merge. Where both differ, as they do between the daemon's own rule and each recorded
// release, which each make the two choices alike, the stage moves once, as the first says: moved
// again, the retros moved back past the same work would turn back to their recorded order
// (moveRetro). The pieces from the first one moved run back to back from its own moment,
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
				continue
			}
			if recorded.retroByRun || r.rule.retroByRun {
				r.shapePerRunRetro(iss, stage, recorded)
				continue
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
// of its own length there, and each fact of the work the piece's old span held moves with it: a
// fact inside the span keeps its offset from the span's start, and a read at the span's end
// (mark.ends) moves to the new span's end, which a length the models drew can move apart from
// that offset, so that the piece decides it as it ends (run.decideEndReads).
func relayStage(stage *stage, was []piece, first int) {
	moment, due := was[first].recStart, was[first].due
	shifts := make([]time.Duration, len(stage.marks))
	moved := make([]bool, len(stage.marks))
	for at := first; at < len(stage.pieces); at++ {
		each := &stage.pieces[at]
		for place, mark := range stage.marks {
			if !each.holds(mark) {
				continue
			}
			shifts[place], moved[place] = moment.Sub(each.recStart), true
			if mark.ends {
				shifts[place] = moment.Add(each.length).Sub(each.recEnd)
			}
		}
		if !each.backAt.IsZero() {
			each.backAt = moment.Add(each.length).Add(each.backAt.Sub(each.recEnd))
		}
		each.recStart, each.recEnd, each.due = moment, moment.Add(each.length), due
		moment, due = each.recEnd, due+each.length
	}
	for place := range stage.marks {
		if moved[place] {
			stage.marks[place].rec = stage.marks[place].rec.Add(shifts[place])
		}
	}
}

// holds says whether the recorded span of the piece holds the fact: a moment of the span, and
// its end for a read that ended the piece (mark.ends), which no other fact at that moment is of.
func (p piece) holds(fact mark) bool {
	if fact.ends {
		return p.spans() && fact.rec.Equal(p.recEnd) || !p.backAt.IsZero() && fact.rec.Equal(p.backAt)
	}
	return !fact.rec.Before(p.recStart) && fact.rec.Before(p.recEnd)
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
// parent links standing then (run.childStands) and the one reading of an open child
// (run.childOpen).
func (r *run) hasOpenChild(iss *issueRun) bool {
	for _, link := range r.children[iss.key] {
		child, held := r.issues[link.child]
		if !held || !r.childStands(link, child) {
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
// work the read is of holds no answer to it. That work is the piece under way, for a read at its
// end as for one inside it (run.decideEndReads), and the piece that ended before it for a read
// the issue runs nothing at, which follows that piece's end.
//
// The record's own answer stands where that piece's send-back is a conflict's: it is the loop the
// record shows, which the run runs as it stands. Where the read is at the piece's end or after
// it, and the send-back there took the work back to implementing or before it, the work the
// conflicting head needs is the rework that move began, under every conflict path: a release
// that moves the head back has no move from implementing, and one that merges the base forward
// asks it of the implementer there (merge_forward.go at legion-v22.14.1). Under a path that moves
// the head back, a read where the issue stands in implementing or before moves nothing either
// (conflictStays). Each such read is decided and counted all the same (decideRead).
//
// Under a rule that lets a conflict in testing or reviewing wait for the round, a loop of a round
// under way waits for its end (endPiece); every other loop is added at once, which ends the work
// under way where the rule moves the issue back.
func (r *run) addConflictLoop(iss *issueRun, ending, roundComplete bool) bool {
	stage := iss.current()
	// Frozen policies act on qualified reads/entries, never the legacy round-end latch.
	if stage == nil || iss.deferred && !roundComplete {
		return false
	}
	place := iss.piece
	if !iss.running {
		place--
	}
	if place < 0 || place >= len(stage.pieces) {
		return false
	}
	stood := stage.pieces[place]
	in := stood.phase
	if !iss.running {
		in = iss.standsAt()
	}
	switch {
	case r.conflictBack(iss, &stood):
		return false
	case (ending || !iss.running) && stood.sentToWork():
		return false
	case r.conflictStays(in):
		return false
	case iss.running && !r.rule.conflictByBaseRules && !roundComplete && r.defersRound(stood.phase):
		iss.deferred = true
		return false
	}
	return r.placeConflictLoop(iss, r.now)
}

// conflictStays says whether the run's rule moves nothing of an issue standing in the phase in
// at a conflicting head: a path that moves such a head back to implementing holds no move from
// implementing or any phase before it (the conflict rows of workflow's table at legion-v20.42.5,
// the red-checks rows at legion-v19.57.3), where the work the conflict needs is already under
// way. A path that merges the base forward asks that merge in any phase.
func (r *run) conflictStays(in phase.Phase) bool {
	if !r.shaped || (r.rule.conflict != conflictMovesBack && r.rule.conflict != conflictChecksRed) {
		return false
	}
	return !raw.StretchPhase(raw.Phase(in))
}

// defersRound says whether the run's rule leaves a round in the phase in to go on at a
// conflicting head rather than acting on it at once.
func (r *run) defersRound(in phase.Phase) bool {
	return r.shaped && r.rule.conflictDefersForRound && (in == phase.Testing || in == phase.Reviewing)
}

// placeConflictLoop puts a drawn conflict loop into the issue's work at at: the rework the loop
// took, each segment of the phase the rule's conflict path names, and the segment the issue
// returned in, of the phase it stood in. A path that moves the issue back opens
// a send-back round with its own cause (conflictBack). A path that keeps the
// phase and merges the base forward opens none. Such a release can still
// record explicit backward returns through another path (assumption 35).
//
// A loop added to the piece under way ends that piece now: the rest of it is work the loop
// replaces, so the facts it placed ahead go stale, and what the record shows at its end — the
// approval, the merge or a send-back — comes at the end of the loop's return, which places the
// facts of the stretch after the piece from there. A loop added after a piece that has ended
// follows it: that piece's end placed those facts already, so the loop places none (quiet).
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
	if iss.running {
		ended, returned := &stage.pieces[place], &added[len(added)-1]
		returned.approved, returned.merged = ended.approved, ended.merged
		returned.back, returned.backFrom, returned.backTo = ended.back, ended.backFrom, ended.backTo
		returned.backMove, returned.backConflict = ended.backMove, ended.backConflict
		returned.backAt, ended.backAt = ended.backAt, time.Time{}
		ended.approved, ended.merged = false, false
		ended.back, ended.backFrom, ended.backTo = "", "", ""
		ended.backMove, ended.backConflict = nil, false
	} else {
		for each := range added {
			added[each].quiet = true
		}
	}
	stage.pieces = slices.Insert(stage.pieces, place+1, added...)
	// Placement succeeded; the earlier round-end latch must not add another loop.
	iss.deferred = false

	switch {
	case cause == "":
	case iss.running:
		sent := &stage.pieces[place]
		sent.back, sent.backFrom, sent.backTo = cause, in, rework
		sent.backMove, sent.backConflict = nil, true
	default:
		r.openRound(iss, piece{back: cause, backFrom: in})
	}
	if iss.running {
		iss.gen++
		r.finishPiece(iss)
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

// conflictBack says whether a conflicting head made the send-back at the end of the piece. It
// keeps that work identity apart from the reporting cause. A recorded send-back uses the evidence
// of its original move (cleanMove). A conflict loop that the simulator added keeps backConflict,
// even under the legacy ambiguous cause. A send-back that the models drew does not keep it. The
// cause still counts each round in the scorecard. The cause does not decide whether a clean
// answer can remove the rework.
func (r *run) conflictBack(iss *issueRun, sent *piece) bool {
	switch {
	case sent.back == "":
		return false
	case sent.backMove != nil:
		return raw.IsConflict(sent.backMove.Cause) && !r.cleanMove(iss.in, sent.backMove)
	}
	return sent.backConflict
}

// dropConflictLoop takes out of the issue's work the conflict loop the record shows answering a
// read that a decision of R2 answered clean: the send-back at the end of the piece under way,
// which the read is of, whether it falls inside the piece or at its end, with the rework that
// send-back caused and the segment the issue returned in. The piece is the forward visit again
// and ends in what that return ended in: its approval, its merge, or a send-back of its own,
// whose round so stands. An ordinary gap read takes back no earlier send-back;
// back explicitly binds a no-worker visit's read to the move it decides. A clean answer leaves
// standing a send-back that no conflicting head made (conflictBack), whatever its cause.
//
// The facts the record shows in the work taken out are facts of no work the issue runs, and go
// with it (dropLoopFacts).
func (r *run) dropConflictLoop(iss *issueRun, back *sendBackRead) bool {
	stage := iss.current()
	if stage == nil {
		return false
	}
	place := iss.piece
	if back != nil {
		place = back.piece
	} else if !iss.running {
		return false
	}
	if place < 0 || place >= len(stage.pieces) {
		return false
	}
	sent := &stage.pieces[place]
	if !r.conflictBack(iss, sent) {
		return false
	}
	in := sent.backFrom
	sent.back, sent.backFrom, sent.backTo = "", "", ""
	sent.backMove, sent.backConflict = nil, false
	sent.backAt = time.Time{}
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
	returned := stage.pieces[last-1]
	if returned.phase == in {
		sent.approved, sent.merged = returned.approved, returned.merged
		sent.back, sent.backFrom, sent.backTo = returned.back, returned.backFrom, returned.backTo
		sent.backMove, sent.backConflict = returned.backMove, returned.backConflict
		if !returned.backAt.IsZero() {
			sent.backAt = sent.recEnd.Add(returned.backAt.Sub(returned.recEnd))
		}
	}
	from := sent.recEnd
	if back != nil {
		from = back.at
	}
	r.dropLoopFacts(iss, stage, from, returned.recEnd)
	if !sent.backAt.IsZero() {
		// Move only the surviving send-back's placement, after removing the loop's
		// facts. The read itself keeps the head, base and moment it originally asked.
		for each := range stage.marks {
			fact := &stage.marks[each]
			if fact.ends && fact.rec.Equal(returned.backAt) {
				fact.rec = sent.backAt
			}
		}
	}
	stage.pieces = slices.Delete(stage.pieces, place+1, last)
	r.touch(iss)
	return true
}

// dropLoopFacts takes out of the stage the facts the record shows in the stretch of a conflict
// loop a decision took out, after the send-back at from up to the end of the return at until: its
// reads, the read at the return's end among them, its filings, its merger's ready marks, the
// openings of its pull requests, which would end a binding of the issue's slot, and the queue
// stays of the pull requests its own work opened, each an obligation of the stage no more. The
// loop's own work opened each pull request whose opening falls in that stretch (readOpenings):
// the opening moves with the work as the stays and the bounds of the loop do, so that a stage a
// rule laid out again (moveRetro) tells them on the moments its work runs at, and not on the
// moments the record gave it.
//
// A stay of the loop of a pull request the loop's own work did not open stands, the pull request
// whose read the decision answered among them, whether it enters the queue there for the first
// time or again: the merge or the removal the record shows for it is what the piece the decision
// leaves standing ends in. It is placed after that piece at its recorded offset from the piece's
// end, as every fact of the stretch after a piece is (run.finishPiece).
func (r *run) dropLoopFacts(iss *issueRun, stage *stage, from, until time.Time) {
	inside := func(at time.Time) bool { return at.After(from) && at.Before(until) }
	var opened []*window.PullRequest
	for _, fact := range stage.marks {
		if fact.pull != nil && inside(fact.rec) {
			opened = append(opened, fact.pull)
		}
	}
	var gone []*queueEntry
	for _, fact := range stage.marks {
		if fact.entry == nil || !inside(fact.rec) {
			continue
		}
		if slices.Contains(opened, r.pullOf(fact.entry.repo, fact.entry.pullRequest)) {
			gone = append(gone, fact.entry)
		}
	}
	stage.marks = slices.DeleteFunc(stage.marks, func(fact mark) bool {
		switch {
		case fact.read != nil:
			return fact.rec.After(from) && !fact.rec.After(until)
		case fact.entry != nil:
			return slices.Contains(gone, fact.entry)
		}
		return inside(fact.rec)
	})
	if len(gone) > 0 {
		taken := func(stay *queueEntry) bool { return slices.Contains(gone, stay) }
		stage.stays = slices.DeleteFunc(stage.stays, taken)
		iss.queueStays = slices.DeleteFunc(iss.queueStays, taken)
	}
}
