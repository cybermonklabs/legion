package workflow

import (
	"cmp"
	"slices"
)

// RootStopEvent is one own event of a stopped root, read from its Dispatch event log. Stops says the
// event stops the root: a move to Backlog or another parked status, the removal of the Legion label,
// or a close. Resumes says it is an authorized move back to todo (StoppedTodoEvent).
type RootStopEvent struct {
	Seq     int64
	Stops   bool
	Resumes bool
}

// RootStop is a stopped root's custody after its own events. Hold is the sequence of the stop that
// holds the root last. Resume is the sequence of the first move back to todo after that stop, zero
// while that stop still holds the root.
type RootStop struct {
	Hold   int64
	Resume int64
}

// RootStopAt folds a stopped root's own events, in the order of its log, from the stop at hold
// (INFRA-3570 R36): a stop holds the root, a person's move back to todo after the stop that holds it
// resumes it, and a later stop holds it again. Another event changes nothing: an in_progress move
// after the todo does not cancel the resume. A move back to todo at or before the stop that holds the
// root resumes nothing.
func RootStopAt(events []RootStopEvent, hold int64) RootStop {
	stop := RootStop{Hold: hold}
	for _, event := range events {
		switch {
		case event.Seq <= stop.Hold:
		case event.Stops || !event.Resumes:
			stop = RootStop{Hold: event.Seq}
		case event.Resumes && stop.Resume == 0:
			stop.Resume = event.Seq
		}
	}
	return stop
}

// TodoResumesRoot says whether the authorized move back to todo at todo resumes the root that the stop
// at hold holds, given the root's own events (RootStopAt). The move itself counts as a resume though
// the log shows it in another form, since its caller has proven it authorized. It resumes the root
// only when the fold ends resumed and no stop after the move holds the root again.
func TodoResumesRoot(events []RootStopEvent, hold, todo int64) bool {
	events = slices.Clone(events)
	at, found := slices.BinarySearchFunc(events, todo, func(event RootStopEvent, seq int64) int { return cmp.Compare(event.Seq, seq) })
	if found {
		events[at].Resumes = !events[at].Stops
	} else {
		events = slices.Insert(events, at, RootStopEvent{Seq: todo, Resumes: true})
	}
	stop := RootStopAt(events, hold)
	return stop.Resume != 0 && todo > stop.Hold
}
