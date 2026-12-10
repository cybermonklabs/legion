package sim

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is where a run reads the state the record shows at the window's start, which the run
// enters there (assumption 6). The run's clock starts at the window's start and nothing of it runs
// before; each issue stands there as the record shows it, read from the record up to that moment,
// which the collection reads from before the window's own span (window.Window.Before).

// enter puts each issue whose recorded work of a stretch began before the window's start into the
// state the record shows it in there:
//
//   - an issue the record shows in flight at the start (recordedFlight) stands at the piece of that
//     work the start falls in: running it, with the part the record ran before the start already
//     run, where the start falls inside it, and due for the next piece at its recorded offset where
//     the start falls between two. It holds the slot the record shows it holding then, or stands
//     released for a wait where the record shows its last slot released so (enterSlot), and it is
//     in flight from the start, with no first start of the run's own.
//   - an issue the record shows done before the start runs nothing of that stretch, is done at
//     the moment the record shows it done, and stands at its next one where the record shows it
//     reopening.
//
// An issue in the line at the start needs no entry: it keeps its recorded arrival and the recorded
// moment its next start falls due, which place it in the line, and the run's first pass, at the
// start, reads it there. The facts of an issue's work before the start — its reads of a merge
// state, the children it filed, its pull requests' stays that ended — are the record's, which no
// run moves; a stay that stood in a merge queue at the start enters the queue there
// (run.readQueues).
//
// Where the record cannot give the place, a piece of a run that takes its lengths from the models
// runs the models' length less the part the record ran before the start, and ends at the start
// where the models give less.
func (r *run) enter() {
	entered := false
	for _, iss := range r.order {
		at, flying := r.startStage(iss)
		if at < 0 {
			continue
		}
		iss.stage = at
		if !flying {
			r.passStage(iss)
			continue
		}
		r.enterStage(iss)
		entered = true
	}
	// The run's first pass reads the issues in flight at the start where they stand, as the
	// window's own daemon did when it booted there.
	if entered {
		r.schedule(event{at: r.now, kind: PassBoot})
	}
}

// startStage is the place of the stage of iss's recorded work that the window's start falls in,
// the last whose work began before the start, and whether the record shows iss in flight there
// (recordedFlight): the run enters that stage where it is, and passes it where it is not
// (run.enter). It is -1 where no stage began before the start, and for an issue the record shows
// no work of, which runs work only where the scenario drew it for an issue the record never
// started, with no recorded state to enter in.
func (r *run) startStage(iss *issueRun) (int, bool) {
	if len(iss.stages) == 0 || len(iss.in.Timeline.Segments) == 0 {
		return -1, false
	}
	at := -1
	for place, stage := range iss.stages {
		if stage.recBase.Before(r.w.From) {
			at = place
		}
	}
	if at < 0 {
		return -1, false
	}
	return at, slices.ContainsFunc(r.flights[iss.key], func(f window.Span) bool { return f.Holds(r.w.From) })
}

// playedFrom is the place of the first stage of iss's work the run plays: the stage the window's
// start falls in where the record shows iss in flight there, the next where it does not, and the
// first where no stage began before the start (startStage). Every stage before it is the record's
// past, of which the run plays no fact.
func (r *run) playedFrom(iss *issueRun) int {
	at, flying := r.startStage(iss)
	switch {
	case at < 0:
		return 0
	case flying:
		return at
	}
	return at + 1
}

// passStage takes the issue past the stretch of work it stands at, which the record shows done
// before the window's start: it stands out of the workflow at the next stretch, which its reopen
// brings, as an issue the run took out of the workflow does (run.leaveIfOver), and the record
// made its first start before the window's. A stretch the record shows closed is done at its
// recorded close, so a link on the issue and a child it is of read it done from the start on.
func (r *run) passStage(iss *issueRun) {
	stage := iss.current()
	iss.exited = stage.exit
	if stage.terminal == completed {
		iss.done = stage.exit
	}
	iss.stage++
	iss.out, iss.entered = true, true
	iss.dueAt, iss.left = time.Time{}, 0
	if next := iss.current(); next != nil {
		iss.dueAt, iss.left = next.arrive, next.pieces[0].length
	}
	r.touch(iss)
}

// enterStage puts the issue at the place in the stretch of work it stands at that the window's
// start falls in, in flight: the last piece the record shows starting before the start, running
// where the start falls inside it, and ended, with the next piece due at its offset, where the
// start falls after its end. The facts of that work from the start on are placed where the record
// gives them (run.placeMarks), and a piece running at the start stands in a turn where its own
// turns stand there (run.readTurn). Its pod stands for what is left at the start of the idle
// period after the last turn the record shows ending by then (run.enterIdle). A piece that ends
// at the start itself ends in the run's first instant, as any piece ends (run.endPiece): the
// reads the record shows at its end are its own, which it decides there, and the send-back at
// its end opens its round there. A run that takes its lengths from the models takes no recorded
// end of a piece: the work it ended comes back to the line at the start. Work running at the
// start has ended the work the record shows ending before it, which is where its work last came
// back to the line (run.placeOf). Unfinished work whose every piece ended before the start
// stands in flight as the record shows it, waiting on the exit the record gives it, or on none.
func (r *run) enterStage(iss *issueRun) {
	stage := iss.current()
	last := 0
	for place, each := range stage.pieces {
		// Moves before the window are already part of the entered state, not
		// pending decisions that can hold the next piece.
		if !each.backAt.IsZero() && each.backAt.Before(r.now) {
			stage.pieces[place].backAt = time.Time{}
		}
		if each.recStart.Before(r.now) {
			last = place
		}
	}
	started := stage.pieces[last]
	iss.entered, iss.started, iss.base = true, true, started.recStart.Add(-started.due)
	if iss.flight.start(r.now) {
		r.changeFlight(1)
	}
	iss.stretch = stretchOf(stage.pieces, last)
	iss.ready = started.phase == phase.Merging && slices.ContainsFunc(iss.in.Timeline.Ready, func(ready time.Time) bool {
		return !ready.Before(started.recStart) && ready.Before(r.now)
	})
	ends := started.recEnd.Equal(r.now)
	switch {
	case r.now.Before(started.recEnd):
		iss.piece, iss.ran = last, r.now.Sub(started.recStart)
		iss.ended = workEndedBy(iss, r.now)
		if r.lengths != nil && !iss.ended.IsZero() {
			iss.ended = r.now
		}
		iss.left = max(started.length-iss.ran, 0)
		iss.running, iss.since = true, r.now
		iss.gen++
		r.placeMarks(iss, r.now, started.recEnd, r.now, iss.gen, false, pace{})
		r.schedule(event{at: r.now.Add(iss.left), kind: PassSegment, issue: iss.key, gen: iss.gen})
		r.readTurn(iss)
	case ends:
		// Nothing of the piece is left to run: it ends below, once the issue stands where the
		// record shows it at the start.
		iss.piece, iss.ran, iss.left = last, r.now.Sub(started.recStart), 0
		iss.running, iss.since = true, r.now
		iss.gen++
	default:
		iss.piece, iss.ran, iss.ended = last+1, 0, started.recEnd
		if !started.backAt.Before(r.now) {
			r.placeSendBack(iss, started, started.recEnd)
		}
		if r.lengths != nil {
			iss.ended = r.now
		}
		var until time.Time
		if iss.piece < len(stage.pieces) {
			next := stage.pieces[iss.piece]
			until, iss.left, iss.dueAt = next.recStart, next.length, iss.base.Add(next.due)
			r.schedule(event{at: iss.dueAt, kind: PassDue, issue: iss.key})
		}
		r.placeMarks(iss, r.now, until, r.now, 0, false, pace{})
	}
	r.bindEntered(iss, stage.pieces[:iss.piece])
	// A course already open in the record needs no new opening in this phase: in
	// particular, accepting keeps a link wait that began before reviewing ended.
	for _, wait := range iss.in.Timeline.Waits {
		if wait.Kind == WaitLink && wait.Start.Before(r.now) && standing(wait.Start, wait.End, r.now) {
			iss.linkWait.begin(iss, r.now, r.waitVisit(iss), "")
			break
		}
	}
	r.enterSlot(iss)
	r.enterIdle(iss)
	r.touch(iss)
	if ends {
		r.endPiece(iss)
	}
	r.leaveIfOver(iss)
}

// workEndedBy is the end of the last piece of iss's recorded work that ended at or before at, the
// zero time where none had: the moment the record shows its work last coming back to the line
// by then (recordPlace).
func workEndedBy(iss *issueRun, at time.Time) time.Time {
	var last time.Time
	for _, stage := range iss.stages {
		for _, each := range stage.pieces {
			if !each.recEnd.After(at) && each.recEnd.After(last) {
				last = each.recEnd
			}
		}
	}
	return last
}

// stretchOf is the moment the record began the run of pieces past implementing that the piece at
// last ends, which the conflict model reads the merges and the boots of (issueRun.stretch): the
// start of the first of those pieces, and the zero time where the piece is of another phase.
func stretchOf(pieces []piece, last int) time.Time {
	if !raw.StretchPhase(raw.Phase(pieces[last].phase)) {
		return time.Time{}
	}
	first := last
	for first > 0 && raw.StretchPhase(raw.Phase(pieces[first-1].phase)) {
		first--
	}
	return pieces[first].recStart
}

// enterSlot gives the issue the slot the record shows it holding at the window's start, taken
// when the record shows it taken, which the run answers from the start; or, where it holds none,
// stands it released for a wait at the moment its last slot was taken back, where the record
// shows that slot taken back for a wait (record.Issue.ReleasedForWaitAt). A slot the reader cannot
// establish (window.SlotSpan.Unknown) that stands at the start may be held or not, so the run
// refuses, naming it, rather than start the issue either way. One that ended before the start
// ended at a slot line, a leave or a move into done, none of them a release for a wait.
func (r *run) enterSlot(iss *issueRun) {
	var given *window.SlotSpan
	for place := range iss.in.Timeline.Slots {
		slot := &iss.in.Timeline.Slots[place]
		if !slot.Start.Before(r.now) {
			continue
		}
		if slot.End.IsZero() || slot.End.After(r.now) {
			if slot.Unknown {
				if r.incomplete == nil {
					input := unknownSlotInput(iss.key, slot, "the slot the run enters it holding at the window's start")
					r.incomplete = &input
				}
				return
			}
			iss.slot, iss.slotSince = true, slot.Start
			iss.slots = append(iss.slots, SlotSpan{Taken: r.now})
			r.holders.add(iss.place)
			r.holdersRead, r.holdersMoved = false, true
			return
		}
		if given == nil || slot.End.After(given.End) {
			given = slot
		}
	}
	if given != nil && given.ForWait {
		iss.forWait, iss.givenAt = true, given.End
	}
}
