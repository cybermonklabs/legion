package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type HolderState string

const (
	HolderWorking HolderState = "working"
	HolderStopped HolderState = "stopped"
	HolderPerson  HolderState = "person"
	HolderIssue   HolderState = "issue"
	HolderIdle    HolderState = "idle"
)

var HolderStates = []HolderState{HolderWorking, HolderStopped, HolderPerson, HolderIssue, HolderIdle}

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

func KnownTime(at time.Time) *time.Time {
	if at.IsZero() {
		return nil
	}
	utc := at.UTC()
	return &utc
}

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
