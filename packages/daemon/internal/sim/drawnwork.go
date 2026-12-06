package sim

import (
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is where a run takes each length and each outcome of the work from the models of
// the spec's R5 rather than from the record (Options.Lengths): the length of each work
// segment, the send-back that follows it, the stay of each pull request in a merge queue with
// its outcome, the time a removed pull request takes to enter the queue again, and the time a
// person takes to answer. A run that is given no models reads none of this, and keeps the
// record's own lengths and outcomes (R2).

// drawLengths gives each work segment of the run a length and turns the models draw, the turns
// of one segment the models hold with its length, and the send-back the models draw after it,
// in place of the record's own. The pieces of a stage then run back to back: the record's own
// gaps between them are the waits the rule decides, and a forecast takes none of them from the
// window it forecasts.
func (r *run) drawLengths() {
	if r.lengths == nil {
		return
	}
	segment, sendBack := r.draws.of(DrawSegment), r.draws.of(DrawSendBack)
	for _, key := range r.keys {
		iss := r.issues[key]
		for _, stage := range iss.stages {
			due := time.Duration(0)
			for at := range stage.pieces {
				each := &stage.pieces[at]
				work := r.lengths.Segment(each.phase, segment)
				each.length, each.turns = work.Length, work.Turns
				each.back, each.backFrom = r.lengths.SendBack(each.phase, sendBack), each.phase
				if each.back == "" {
					each.backFrom = ""
				}
				each.due = due
				due += each.length
				r.drew[DrawnSegment]++
				r.drew[DrawnSendBack]++
			}
		}
		if len(iss.stages) > 0 {
			iss.left = iss.stages[0].pieces[0].length
		}
	}
}

// drawAnswers gives each ask of the window the moment the models say a person answered it: its
// own opening plus the time they draw. The record's own asks open the waits, which R5 takes
// from the held-out window; only the time they wait is the models'.
func (r *run) drawAnswers() {
	if r.lengths == nil {
		return
	}
	draw := r.draws.of(DrawAnswer)
	r.answers = make(map[string][]time.Time, len(r.keys))
	for _, key := range r.keys {
		asks := r.w.Issues[key].Asks
		if len(asks) == 0 {
			continue
		}
		answered := make([]time.Time, len(asks))
		for at, ask := range asks {
			answered[at] = ask.Opened.Add(r.lengths.Answer(draw))
			r.drew[DrawnAnswer]++
		}
		r.answers[key] = answered
	}
}

// answeredAt is when the ask at place of the issue key was answered: the moment the models
// drew where the run takes its lengths from them, and the record's own otherwise.
func (r *run) answeredAt(key string, place int, ask window.Ask) time.Time {
	if answers := r.answers[key]; place < len(answers) {
		return answers[place]
	}
	return ask.Answered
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
// is no re-entry, which keeps the run's clock moving. From that moment the issue whose work
// it is counts it, as it counts a stay it has offered.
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
		repo: entry.repo, pullRequest: entry.pullRequest, issue: entry.issue,
		otherProject: entry.otherProject, recEntered: entry.recEntered, counted: true,
	}
	if iss := r.issues[again.issue]; iss != nil {
		iss.inQueue++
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
