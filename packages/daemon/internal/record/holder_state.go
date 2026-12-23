package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// HolderState is what one holder of an admission slot is doing with it: at work, stopped,
// waiting on a person, waiting on another issue, or idle. The slots reading counts the holders by
// it (SlotsReading) and each holder's slot in the state carries it (api.SlotView.State), so a
// reader of `legion state` sees what the slots in use are being used for rather than only how
// many there are. A holder is in exactly one state, the first of HolderStates that holds for it
// (HolderStateOf).
type HolderState string

const (
	// HolderWorking is a holder whose work is under way or on its way: a claim of it in a turn (an
	// open turn: a compaction is none), a start of one of its claims on its way (a start row the
	// outbox holds, a claim not yet ready, or a released pod coming back for one of its claims), or
	// a task queued to a claim of it that no turn has taken yet.
	HolderWorking HolderState = "working"
	// HolderStopped is a holder whose work has stopped: its phase is held, or a claim of it is one
	// nothing will wake (claim_stopped in its why).
	HolderStopped HolderState = "stopped"
	// HolderPerson is a tree root waiting on a person, on an ask of its architect or on its
	// design gate (awaiting_person).
	HolderPerson HolderState = "person"
	// HolderIssue is a holder that waits on another issue, an unfinished Dispatch blocker or an
	// open child, and keeps its slot through that wait under the slot rule it is read under.
	HolderIssue HolderState = "issue"
	// HolderIdle is a holder none of the four above is true of: its turns ended, or none began.
	HolderIdle HolderState = "idle"
)

// HolderStates is the precedence of the holder states: a holder is in the first state of this
// list that holds for it. A holder in a turn that also waits on an issue is working, and so is a
// held holder whose claim is in a turn, because the turn is the work the slot is spent on.
var HolderStates = []HolderState{HolderWorking, HolderStopped, HolderPerson, HolderIssue, HolderIdle}

// HolderFacts is everything one slot holder's state is read from: its record, its slot, and what
// its claims, its outbox rows, its hold, its wait on a person and its wait on another issue say,
// each with the time it began where the record holds one. The admission pass (for the tick
// notice) and the state projection each gather these from their own reads and hand them to
// HolderStateOf, so the two name a holder's state by one rule.
type HolderFacts struct {
	Issue        Issue
	AdmittedAt   time.Time
	InTurn       []time.Time
	OnItsWay     []time.Time
	HeldSince    *time.Time
	Stranded     bool
	StoppedAt    *time.Time
	Person       bool
	PersonSince  *time.Time
	WaitsOnIssue bool
	WaitSince    *time.Time
	LastTurnEnd  *time.Time
}

// HolderStateOf is the state of the holder f describes, the first of HolderStates that holds for
// it, and the time it entered that state: for working, the oldest start of an open turn of its
// claims (InTurn), or else, where no claim is in a turn, the oldest time of its work on its way
// (OnItsWay); for stopped, when its hold began or its claim stopped; for person, where the wait
// began; for issue, when the wait began; for idle, its newest lastTurnEnd, or its slot's
// admittedAt where no turn has ended. The time is nil where the record holds none for the state,
// which a state begun before the record kept its time is.
//
// Idle is timed from the later of the newest lastTurnEnd and the slot's admittedAt: a turn that
// ended before the holder took the slot it holds now, one of a run the holder had before a
// re-admission, is no idle time of this slot's.
func HolderStateOf(f HolderFacts) (HolderState, *time.Time) {
	switch {
	case len(f.InTurn) > 0:
		return HolderWorking, oldestTime(f.InTurn)
	case len(f.OnItsWay) > 0:
		return HolderWorking, oldestTime(f.OnItsWay)
	case f.Issue.Phase == phase.Held:
		return HolderStopped, f.HeldSince
	case f.Stranded:
		return HolderStopped, f.StoppedAt
	case f.Person:
		return HolderPerson, f.PersonSince
	case f.WaitsOnIssue:
		return HolderIssue, f.WaitSince
	}
	since := KnownTime(f.AdmittedAt)
	if f.LastTurnEnd != nil && (since == nil || f.LastTurnEnd.After(*since)) {
		since = KnownTime(*f.LastTurnEnd)
	}
	return HolderIdle, since
}

func oldestTime(times []time.Time) *time.Time {
	var oldest *time.Time
	for _, at := range times {
		if at.IsZero() {
			continue
		}
		if oldest == nil || at.Before(*oldest) {
			oldest = KnownTime(at)
		}
	}
	return oldest
}

// KnownTime is at in UTC, as every time of the slots reading is written, or nil for the zero
// time, which is a time the record does not hold.
func KnownTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

// HolderClaim is one claim of a slot holder as the holder's state reads it: whose claim it is, the
// state it stands in, the times that state is dated by, and when a start of it that is on its way
// was queued. The admission pass reads these from the store's own narrow read
// (Store.HolderClaims) for the tick notice, and the state's caller reads them through that same
// statement for the state's projection (projection.Inputs.HolderClaims), so the two read a holder
// from one shape. A time the record does not hold is the zero time.
//
// A claim a start the outbox holds stands for, and the record holds no row of yet, is one too: a first
// start no lane has run, or one waiting behind its issue's branch, on its backoff or under a
// project's pause. Its HolderClaim has no Token and no State, and carries its Issue, the Role
// its oldest start names and its StartQueuedAt alone.
type HolderClaim struct {
	Token          claim.Token
	Issue          string
	Role           claim.Role
	Tree           string
	State          supervise.ClaimState
	SuspendedBy    supervise.SuspendSource
	LastTurnStart  time.Time
	LastTurnEnd    time.Time
	QueuedAt       time.Time
	StartingSince  time.Time
	StartQueuedAt  time.Time
	WakeAt         time.Time
	Pending        bool
	ProcessEndedAt time.Time
	StartOwedSince time.Time
	StoppedAt      time.Time
}

// HolderClaimsOf is claims as a slot holder's state reads them, for a caller that holds only
// whole claims: a test that hands a projection its holders' claims (projection.Inputs.HolderClaims).
// A claim on no issue, the project's controller's, is read too and matches no holder. It reads no
// outbox row, no resume and no stored move, so each claim's StartQueuedAt, WakeAt and
// StartingSince are the zero time and no start of a claim the record holds no row of is read: a
// claim not yet ready is dated by the task it holds alone. A task a turn confirmed is read as
// none, as the store's read reads it (HolderClaim.Pending).
func HolderClaimsOf(claims []supervise.Claim) []HolderClaim {
	read := make([]HolderClaim, 0, len(claims))
	for _, c := range claims {
		held := HolderClaim{
			Token: c.Token, Issue: c.Issue, Role: c.Role, Tree: c.Tree, State: c.State, SuspendedBy: c.SuspendedBy,
			LastTurnStart: c.LastTurnStart, LastTurnEnd: c.LastTurnEnd,
			ProcessEndedAt: c.ProcessEndedAt(), StartOwedSince: c.OwedStartSince(),
		}
		if c.Pending != nil && c.Pending.ConfirmedAt.IsZero() {
			held.Pending, held.QueuedAt = true, c.Pending.QueuedAt
		}
		if c.State == supervise.StateFailed {
			held.StoppedAt = c.FailedAt
		}
		read = append(read, held)
	}
	return read
}

// HolderClaimFacts sets on facts what the claims of its holder say: the claims in a turn, the
// starts under way or on their way, the launches owed and the tasks no turn has taken
// (OnItsWay), the newest turn's end, and, where stranded names a claim of the holder, that it is
// stranded and the oldest time one of those claims stopped. claims are claims the caller read, of
// any issue (the slots reading hands in the holder's own alone); the holder's own are those on its
// issue.
//
// A claim is in a turn where it is stored working, its times show an open turn
// (supervise.OpenTurnOf), and no report has found its process gone (ProcessEndedAt). One stored
// working with no open turn, as a compaction leaves it (supervise's compactStart), is read by its
// other facts, as a ready or an idle claim is: the task it holds that no turn took (QueuedAt), and
// the starts of that claim on their way. Ready, idle and working are the states of a claim whose
// agent is up (supervise.SaidReady), where a task it holds while it is in no turn is one no turn
// has taken yet. The task a suspended, failed or retired claim holds is no work under way: what
// stops that claim is its own stop. A claim whose start has not reached its agent's ready
// (supervise.IsStarting) adds the moment that start began (StartingSince), the moment the launch
// it is was raised (StartOwedSince), which a relaunch paced before it was let out raised earlier,
// and the task it holds where it holds one (QueuedAt); nothing else of it dates a start.
//
// A claim whose process a report found gone (ProcessEndedAt) is in no turn whatever its times
// say, since a turn counts only while its own process lives. Its owed launch dates work from its
// actual raise (StartOwedSince). An unconfirmed task dates work independently from its original
// queue (QueuedAt), unless the claim stopped. A refused take-back leaves that task confirmed,
// so it dates nothing. A refused launch with no task or other start owes no work. The end of a
// stale open turn is that process end for the idle reading alone, without changing operational
// turn times. A process already idle ended no turn when it died. A claim whose process lives
// keeps its own turn or idleness, whatever launch is parked to replace it.
//
// A start of a claim on its way is each start row the outbox holds of it (StartQueuedAt), and the
// wake of a released pod coming back for it (WakeAt) while it is released, or is live and
// has not yet taken the woken turn: a wake a failed, retired or otherwise suspended claim took is
// one that ended in that stop. Neither is read of a claim stranded names: nothing will wake that
// claim, which is what workflow.Stranded weighs its queued starts and its wake to say — a start
// that waits on a suspension the operator or the controller holds, one that will not reach the
// claim, and a wake that ran out of workflow.StrandedReleaseWake with no turn.
func HolderClaimFacts(facts *HolderFacts, claims []HolderClaim, stranded map[claim.Token]bool) {
	var stops []time.Time
	for _, c := range claims {
		if c.Issue != facts.Issue.Key {
			continue
		}
		turnStart, open := supervise.OpenTurnOf(c.LastTurnStart, c.LastTurnEnd)
		switch {
		case !c.ProcessEndedAt.IsZero():
			if !c.StartOwedSince.IsZero() {
				facts.OnItsWay = append(facts.OnItsWay, c.StartOwedSince)
			}
			if c.Pending && !supervise.IsGone(c.State) {
				facts.OnItsWay = append(facts.OnItsWay, c.QueuedAt)
			}
		case supervise.IsStarting(c.State):
			facts.OnItsWay = append(facts.OnItsWay, c.StartingSince, c.StartOwedSince)
			if c.Pending {
				facts.OnItsWay = append(facts.OnItsWay, c.QueuedAt)
			}
		case c.State == supervise.StateWorking && open:
			facts.InTurn = append(facts.InTurn, turnStart)
		case c.Pending && supervise.SaidReady(c.State):
			facts.OnItsWay = append(facts.OnItsWay, c.QueuedAt)
		}
		if !c.LastTurnEnd.IsZero() && (facts.LastTurnEnd == nil || c.LastTurnEnd.After(*facts.LastTurnEnd)) {
			facts.LastTurnEnd = KnownTime(c.LastTurnEnd)
		}
		if c.State == supervise.StateWorking && open && !c.ProcessEndedAt.IsZero() &&
			(facts.LastTurnEnd == nil || c.ProcessEndedAt.After(*facts.LastTurnEnd)) {
			facts.LastTurnEnd = KnownTime(c.ProcessEndedAt)
		}
		if stranded[c.Token] {
			facts.Stranded = true
			stops = append(stops, c.StoppedAt)
			continue
		}
		if !c.StartQueuedAt.IsZero() {
			facts.OnItsWay = append(facts.OnItsWay, c.StartQueuedAt)
		}
		released := c.State == supervise.StateSuspended && c.SuspendedBy == supervise.SuspendedByReleased
		if !c.WakeAt.IsZero() && (released || !supervise.IsGone(c.State)) {
			facts.OnItsWay = append(facts.OnItsWay, c.WakeAt)
		}
	}
	if facts.Stranded {
		facts.StoppedAt = oldestTime(stops)
	}
}
