package sim

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is where a run takes each length and each outcome of the work from the models of
// the spec's R5 rather than from the record (Options.Lengths): the length of each work
// segment, the send-back that follows it with the rework it adds, the stay of each pull request
// in a merge queue with its outcome, the time a removed pull request takes to enter the queue
// again, and the time a person takes to answer. A run that is given no models reads none of
// this, and keeps the record's own lengths and outcomes (R2).

// drawnRounds is the most send-back rounds a run that draws its outcomes adds to one stretch of
// an issue's work (drawStage). Each segment of a round draws its own send-back, so the rounds
// end where the models' chance of a send-back after a phase is below one; the bound ends them
// where that chance is one, as in models whose every segment of a phase was sent back. No issue
// of the three recorded windows took more than 29 send-backs, a conflict's left out, in one
// window's span, so the bound ends no round of models fitted on them (assumption 30).
const drawnRounds = 32

// dropRounds takes out of each issue's recorded work the send-back rounds the record shows
// inside the window, where the run draws its outcomes from the models (forwardWork): a
// send-back is an outcome of the window a forecast is about, so the models alone say whether a
// segment is sent back and how much rework follows (drawLengths). It runs before the scenario
// draws the work of an issue the record never started, which so takes its donor's forward work.
func (r *run) dropRounds() {
	if r.lengths == nil {
		return
	}
	for _, key := range r.keys {
		for _, stage := range r.issues[key].stages {
			stage.pieces = forwardWork(stage.pieces, r.w.From)
		}
	}
}

// forwardWork is the pieces of a stage with each send-back round the record shows inside the
// window taken out: the piece the move sent back and the rework after it, up to the piece in
// which the issue came back into the phase the move left, which stays as the forward visit of
// that phase. A round the window's end cuts keeps the piece it sent back, the last forward
// visit the record shows, and none of its rework. A round sent back by a piece that ended
// before from is the state the run enters at the window's start (run.enter), and stays. A piece
// running at from is that state too: it stays as the forward visit of its phase, with what the
// record ran of it before from, and ends in what the visit the issue came back in ended in, while
// the round it is sent back by after from goes.
func forwardWork(pieces []piece, from time.Time) []piece {
	out := make([]piece, 0, len(pieces))
	for at := 0; at < len(pieces); at++ {
		kept := pieces[at]
		for kept.back != "" && !kept.recEnd.Before(from) {
			back := at + 1
			for back < len(pieces) && pieces[back].phase != kept.backFrom {
				back++
			}
			if back == len(pieces) {
				return append(out, kept)
			}
			returned := pieces[back]
			if kept.recStart.Before(from) {
				kept.back, kept.backFrom, kept.backTo = returned.back, returned.backFrom, returned.backTo
				kept.backMove, kept.backConflict = returned.backMove, returned.backConflict
				kept.approved, kept.merged = returned.approved, returned.merged
				returned = kept
			}
			kept, at = returned, back
		}
		out = append(out, kept)
	}
	return out
}

// drawLengths gives each work segment of the run a length and turns the models draw, the turns
// of one segment the models hold with its length, and the send-back the models draw after it
// with the round of rework it adds (drawStage), in place of the record's own. The pieces of a
// stage then run back to back: the record's own gaps between them are the waits the rule
// decides, and a forecast takes none of them from the window it forecasts.
func (r *run) drawLengths() {
	if r.lengths == nil {
		return
	}
	segment, sendBack := r.draws.of(DrawSegment), r.draws.of(DrawSendBack)
	for _, key := range r.keys {
		iss := r.issues[key]
		for _, stage := range iss.stages {
			r.drawStage(stage, iss.in, segment, sendBack)
		}
		if len(iss.stages) > 0 {
			iss.left = iss.stages[0].pieces[0].length
		}
	}
}

// drawStage draws the work of one stage, whose pieces are its forward work (forwardWork): each
// piece's length and turns, and the send-back after it. A send-back adds its round after the
// piece, as a conflict decision adds a loop (run.placeConflictLoop): the rework, one piece of
// each phase of the stage's own forward work from the phase the models move the work back to
// up to the phase it was sent back from (reworkOf), then the piece the issue comes back in, of
// that phase. Each piece of a round draws its own length, turns and send-back, as any piece
// does, up to drawnRounds rounds a stage. A send-back that the models draw is ordinary rework,
// whatever cause they draw, `red_checks_or_conflict` included. A run that draws its outcomes from
// the models draws every conflict from the conflict model (run.conflictBack). A piece of the
// issue's own record that ended before the window's start is the state the run enters there
// (run.enter): it keeps the send-back the record shows, and adds no round. The pieces run back to
// back from the stage's start.
func (r *run) drawStage(stage *stage, in *window.Issue, segment, sendBack *rand.Rand) {
	own := len(in.Timeline.Segments) > 0
	// Future terminal facts of the held-out window are outcomes, not forecast inputs.
	// Drawn forward work ends when its modelled pieces and queue obligations finish;
	// recorded parking or censoring does not change that.
	stage.terminal, stage.exit, stage.worked = completed, time.Time{}, time.Time{}
	forward := stage.pieces
	path := make([]phase.Phase, len(forward))
	for at, each := range forward {
		path[at] = each.phase
	}
	pieces, rounds := make([]piece, 0, len(forward)), 0
	var draw func(each piece)
	draw = func(each piece) {
		if !each.answer.IsZero() {
			each.length, each.turns = max(each.answer.Sub(each.recStart), 0), nil
			each.back, each.backFrom, each.backTo = "", "", ""
			each.backAt, each.backMove, each.backConflict = time.Time{}, nil, false
			pieces = append(pieces, each)
			return
		}
		work := r.lengths.Segment(each.phase, segment)
		each.length, each.turns = work.Length, work.Turns
		if each.phase == phase.AwaitingPerson {
			each.turns = nil
		}
		r.drew[DrawnSegment]++
		if own && each.recEnd.Before(r.w.From) {
			pieces = append(pieces, each)
			return
		}
		cause, to := r.lengths.SendBack(each.phase, sendBack)
		r.drew[DrawnSendBack]++
		each.back, each.backFrom, each.backTo = "", "", ""
		each.backMove, each.backConflict = nil, false
		if cause == "" || rounds == drawnRounds {
			pieces = append(pieces, each)
			return
		}
		rounds++
		// The piece sent back ends in no approval and no merge: those come at the end of the
		// piece the issue comes back in.
		approved, merged := each.approved, each.merged
		each.back, each.backFrom, each.backTo, each.approved, each.merged = cause, each.phase, to, false, false
		pieces = append(pieces, each)
		walk := reworkOf(path, to, each.phase)
		if walk == nil && to != "" {
			draw(piece{phase: to, recStart: each.recEnd, recEnd: each.recEnd})
		}
		for _, rework := range walk {
			draw(piece{phase: rework, recStart: each.recEnd, recEnd: each.recEnd})
		}
		draw(piece{phase: each.phase, recStart: each.recEnd, recEnd: each.recEnd, approved: approved, merged: merged})
	}
	for _, each := range forward {
		// Bind only original forward person pieces, never the synthetic pieces draw adds.
		// No endpoint or held-out answer participates in that identity decision.
		if own && each.phase == phase.AwaitingPerson {
			each.answer = r.personAnswer(in, each.recStart)
		}
		draw(each)
	}
	due := time.Duration(0)
	for at := range pieces {
		pieces[at].due = due
		// An absolute answer supplies no fresh duration to a later start. Following modeled
		// pieces fall due back to back from the actual end, not a second response interval.
		if pieces[at].answer.IsZero() {
			due += pieces[at].length
		}
	}
	stage.pieces = pieces
}

// reworkOf is the phases of the rework a send-back from the phase sent back to the phase to
// adds, in the stage's forward work path: each phase of path from its first visit of to up to
// its first visit of sent after that, which is the walk the record's own rounds take, and nil
// where path holds no visit of to before one of sent, whose rework is to alone. A round of a
// send-back the models hold no move of, to being "", is the piece the issue comes back in
// alone. A piece of a round is of no recorded moment of its own, so the facts of the issue's
// work that the record places by their moments fall in none of it.
func reworkOf(path []phase.Phase, to, sent phase.Phase) []phase.Phase {
	from := slices.Index(path, to)
	if to == "" || from < 0 {
		return nil
	}
	if end := slices.Index(path[from+1:], sent); end >= 0 {
		return path[from : from+1+end]
	}
	return nil
}

// askApproval is the recorded kind of a document's approval request (record.AskApproval). The
// simulator holds this word itself, so a later daemon word changes no reading of the same saved
// input when a person wait names a document but no ask.
const askApproval = "approval"

// personAnswer binds a recorded person piece to its wait by start alone. An explicit ask ID
// wins; without one, an exact artifact with one eligible approval is enough. Ask records hold
// no version, so none is inferred. Ambiguous or missing identity retains the Segment model.
// This is called only on original forward pieces, before generated rework exists.
func (r *run) personAnswer(in *window.Issue, start time.Time) time.Time {
	var answer time.Time
	var bound string
	for _, wait := range in.Timeline.Waits {
		if wait.Kind != window.WaitPerson || !wait.Start.Equal(start) {
			continue
		}
		match := -1
		for at, ask := range in.Asks {
			if ask.Opened.After(wait.Start) {
				continue
			}
			if wait.Ask != "" {
				if ask.ID != wait.Ask {
					continue
				}
			} else if wait.Artifact == "" || ask.Kind != askApproval || ask.Artifact != wait.Artifact {
				continue
			}
			if match >= 0 {
				return time.Time{}
			}
			match = at
		}
		if match < 0 {
			continue
		}
		ask := in.Asks[match]
		if bound != "" && bound != ask.ID {
			return time.Time{}
		}
		bound, answer = ask.ID, r.answeredAt(ask.ID, ask.Answered)
	}
	return answer
}

// drawAnswers samples each ask once before lengths and signals read it. Its opening is input;
// the modeled close is that opening plus the sampled duration, never a held-out answer or state.
func (r *run) drawAnswers() {
	if r.lengths == nil {
		return
	}
	draw := r.draws.of(DrawAnswer)
	take := func(id string, opened time.Time) {
		if _, known := r.answers[id]; known {
			return
		}
		if r.answers == nil {
			r.answers = make(map[string]time.Time)
		}
		r.answers[id] = opened.Add(r.lengths.Answer(draw))
		r.drew[DrawnAnswer]++
	}
	for _, key := range r.keys {
		for _, ask := range r.w.Issues[key].Asks {
			take(ask.ID, ask.Opened)
		}
	}
	for _, ask := range r.w.Signals.Asks {
		take(ask.ID, ask.Opened)
	}
}

// answeredAt is the ask's absolute sampled answer moment in a modeled run, or its recorded
// answer in replay. Both the person piece and approvals signal read this same answer.
func (r *run) answeredAt(id string, recorded time.Time) time.Time {
	if answer, drawn := r.answers[id]; drawn {
		return answer
	}
	return recorded
}

// drawStay gives a pull request offered to a merge queue the outcome the models draw in place
// of the record's own: how long it stays there and whether it merges. It is drawn when the
// stay is offered, before any merge rule reads it, and re-based on the moment the stay enters
// the queue, so that a rule reads no exit of the window the forecast is about.
func (r *run) drawStay(entry *queueEntry, from time.Time) {
	if r.lengths == nil {
		return
	}
	if !entry.drawn {
		entry.stays, entry.merged = r.lengths.Stay(entry.repo, entry.otherProject, r.draws.of(DrawStay))
		entry.drawn, entry.cause = true, ""
		r.drew[DrawnStay]++
	}
	entry.recExited = from.Add(entry.stays)
}

// drawRemoval is the cause the models give a removal from the merge queue of repo, which
// stands in place of the cause the record or the merge rule's own work named.
func (r *run) drawRemoval(repo string) string {
	r.drew[DrawnRemoval]++
	return r.lengths.Removal(repo, r.draws.of(DrawStay))
}

// drawGroupRun is how long one group of the repository's merge queue runs and whether its
// checks fail, as the models give it: what a merge rule that builds groups reads in place of
// the runs the held-out window records (Queue.Run).
func (r *run) drawGroupRun(repo string) (time.Duration, bool) {
	r.drew[DrawnGroupRun]++
	return r.lengths.GroupRun(repo, r.draws.of(DrawStay))
}

// reEnter puts a pull request the queue removed before the queue again, after the time the
// models say it takes to come back: under the models a removed pull request comes back,
// because its work has still to merge, and the run holds no other end for it. A time of none
// is no re-entry, which keeps the run's clock moving. From that moment the issue whose stage
// held the removed stay counts it, as it counts a stay it has offered.
func (r *run) reEnter(entry *queueEntry) {
	if r.lengths == nil {
		return
	}
	waits := r.lengths.ReEnter(entry.repo, r.draws.of(DrawStay))
	r.drew[DrawnReEnter]++
	if waits <= 0 {
		return
	}
	again := &queueEntry{
		repo: entry.repo, pullRequest: entry.pullRequest, issue: entry.issue, owner: entry.owner,
		otherProject: entry.otherProject, recEntered: entry.recEntered, counted: true,
	}
	if again.owner != nil {
		again.owner.inQueue++
	}
	r.schedule(event{at: r.now.Add(waits), kind: PassMerge, repo: again.repo, enter: again})
}

// drawnFrom is each distribution the models gave the run a length or an outcome from, with
// where its lengths came from and how many draws the run made (Report.Distributions), in the
// order of drawnKinds. A run that drew nothing of a kind names it not.
func (r *run) drawnFrom() []Distribution {
	var out []Distribution
	for _, kind := range drawnKinds {
		draws := r.drew[kind]
		if draws == 0 {
			continue
		}
		out = append(out, Distribution{Name: string(kind), From: r.drawnSource(kind), Draws: draws})
	}
	return out
}

// drawnKinds is every kind of value a run takes from the models, in the order its output names
// them.
var drawnKinds = []Drawn{
	DrawnSegment, DrawnSendBack, DrawnStay, DrawnGroupRun, DrawnRemoval, DrawnReEnter,
	DrawnAnswer, DrawnConflictLoop,
}

// drawnSource is where the lengths of one kind came from: the models' own answer, and, for the
// conflict loops, which a run with no models draws from its own window, the window's loops, and
// which a run given an empty pool takes from the models' work segments (run.drawLoop).
func (r *run) drawnSource(kind Drawn) string {
	if kind == DrawnConflictLoop && r.ownLoops {
		return pluralLoops(len(r.loops)) + " of the window's own record"
	}
	if r.lengths == nil {
		return pluralLoops(len(r.loops)) + " the models hold"
	}
	if kind == DrawnConflictLoop && len(r.loops) == 0 {
		return "no conflict loop the models hold: each loop's rework and return are lengths of " + r.lengths.From(DrawnSegment)
	}
	return r.lengths.From(kind)
}

// pluralLoops names a number of conflict loops.
func pluralLoops(loops int) string {
	if loops == 1 {
		return "the one conflict loop"
	}
	return "the " + strconv.Itoa(loops) + " conflict loops"
}
