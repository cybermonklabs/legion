package sim

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// This file is the spec's R6 read over a run's own work: what each holder of one of the cap's
// admission slots is doing with it. The deployment reads it from its store
// (record.HolderStateOf) and a run reads it from the work it runs, in the same words and by the
// same precedence, so that a reading of production and a reading of a simulation say the same
// thing of the same holder. The idle signal of R11 counts the holders this reading leaves idle
// (signals.IdleShare), and the measures of R4 count their hours.

// holderFacts is what a run knows at its own moment of one issue that holds a slot. A zero
// moment is a fact that does not stand: the holder runs no work, nothing holds it, it waits on
// nobody. Start eligibility supplies one wait (run.heldOf); an unfinished link can also supply
// the issue fact even when it holds no start.
type holderFacts struct {
	// working is when the work under way began, which is a turn of one of the issue's roles.
	working time.Time
	// held is when the hold standing on the issue began, or, under a caller's own rule, the hold
	// standing on an ancestor of it (WaitHeld). An accepted ancestor's wait is none
	// (WaitAcceptedAncestor).
	held time.Time
	// person is when its explicit awaiting_person piece began, or its design gate closed.
	person time.Time
	// issue is when its wait on another issue began: an unfinished blocked_by link, or a child
	// of it that is still open.
	issue time.Time
	// took is when it took the slot it holds now, and ended when the last work it ran ended,
	// the zero time where none has.
	took  time.Time
	ended time.Time
}

// state is the holder's state and the moment it entered it: the first of record.HolderStates
// that holds for it, as R6 gives the five. Work under way stands before every wait, because the
// turn is what the slot is being spent on; a hold stands before a wait on a person, and that
// before a wait on another issue. A holder none of the four is true of is idle, from the later
// of the end of its last work and the moment it took this slot: work that ended before it took
// this slot, work of a run it had before it was admitted again, is no idle time of this slot's.
//
// The daemon reads two further facts into these states that no recorded window holds, so a run
// reads neither: a start or a task of one of the holder's roles on its way, which it counts as
// working (record.HolderFacts.Starting and PendingTasks), and a claim nothing will wake, which
// it counts as stopped beside a held phase (record.HolderFacts.Stranded). A run reads working
// from the work under way and stopped from the hold alone.
func (f holderFacts) state() (record.HolderState, time.Time) {
	switch {
	case !f.working.IsZero():
		return record.HolderWorking, f.working
	case !f.held.IsZero():
		return record.HolderStopped, f.held
	case !f.person.IsZero():
		return record.HolderPerson, f.person
	case !f.issue.IsZero():
		return record.HolderIssue, f.issue
	}
	since := f.took
	if f.ended.After(since) {
		since = f.ended
	}
	return record.HolderIdle, since
}

// holderFacts is what the run knows of the holder iss at the run's moment: the work it runs, the
// wait that stands over it, the slot it holds and the end of the work it last ran. Start waits
// use the run's kept reading (run.heldOf). A standing unfinished link also counts as an issue
// wait when it keeps the slot without holding a later start, as blockers.KeptWaits reads it.
// An accepted ancestor's wait holds the start and is no fact of the holder's: the daemon holds
// such an issue in its line (record.HeldUnderAccepted) and reads it as a holder with no held
// phase (record.HolderStateOf), so it reads as a holder no start wait holds does: working while
// a turn of it runs, and otherwise idle, or issue where a kept link stands.
func (r *run) holderFacts(iss *issueRun) holderFacts {
	facts := holderFacts{took: iss.slotSince, ended: iss.ended}
	if iss.running {
		if iss.standsAt() == phase.AwaitingPerson {
			facts.person = iss.since
		} else {
			facts.working = iss.since
			return facts
		}
	}
	kind, since := r.heldOf(iss)
	switch kind {
	case WaitHeld:
		facts.held = since
	case WaitGate:
		facts.person = since
	case WaitLink, WaitChildren:
		facts.issue = since
	default:
		// No start wait holds the holder, or only an accepted ancestor does
		// (WaitAcceptedAncestor), which is no fact of the holder's.
		if facts.person.IsZero() {
			facts.issue, _ = r.unfinishedLink(iss)
		}
	}
	return facts
}

// idleHolders is how many of the cap's slots the run's issues hold at its moment, and the moment
// each holder standing idle became idle: what the idle signal is read from (signals.IdleAt). The
// moments are kept in a slice of the run's own, so no pass allocates one, and only the issues
// that hold a slot are walked (run.holders).
func (r *run) idleHolders() (int, []time.Time) {
	holders := 0
	r.idle = r.idle[:0]
	for iss := range r.each(r.holders) {
		holders++
		if state, since := r.holderFacts(iss).state(); state == record.HolderIdle {
			r.idle = append(r.idle, since)
		}
	}
	return holders, r.idle
}
