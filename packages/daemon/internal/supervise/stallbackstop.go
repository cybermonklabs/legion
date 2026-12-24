package supervise

import (
	"context"
	"time"
)

func (s StepRecord) LastStep() time.Time {
	if s.At.Before(s.TurnStartedAt) {
		return s.TurnStartedAt
	}
	return s.At
}

type StallBackstopStop struct {
	Step            StepRecord
	LastStep        time.Time
	Bound           time.Duration
	End             ProcessEnd
	WakeDue         time.Time
	StopUnconfirmed bool
	LaunchFailures  int
}

func (m *Machine) backstopStalledTurn(ctx context.Context, ev StallBackstop) error {
	if frozen, err := ActorFrozen(ctx, m.deps.Runtime, m.claim.Locator); err != nil || frozen {
		return err
	}
	last := m.claim.Step.LastStep()
	thawed, err := ActorThawedAt(ctx, m.deps.Runtime, m.claim.Locator)
	if err != nil {
		return err
	}
	if thawed.After(last) {
		last = thawed
	}
	if m.steppedAt.After(last) {
		last = m.steppedAt
	}
	if last.IsZero() || !last.Add(ev.Bound).Before(m.deps.Clock.Now()) {
		m.log.Info("supervise: the stall backstop found the claim's record inside its bound; the turn is left alone",
			"bound", ev.Bound, "deadline", ev.Deadline, "lastStep", last, "tool", ev.Step.Tool, "callId", ev.Step.CallID)
		return nil
	}
	if m.wake != nil {
		m.log.Info("supervise: the stall backstop found this claim already queued for a wake; its turn is left to that wake",
			"kind", m.wake.kind, "due", m.wake.due(), "bound", ev.Bound, "deadline", ev.Deadline, "lastStep", last)
		return nil
	}
	suspended := m.held != nil
	incarnation := noProcessRecorded
	if loc := m.claim.Locator; loc != nil {
		incarnation = loc.Incarnation
	}
	m.log.Warn("supervise: the daemon's stall backstop ends a turn whose agent stopped stepping; the task it was serving stays owed",
		"incarnation", incarnation, "bound", ev.Bound, "deadline", ev.Deadline,
		"lastStep", last, "turnStartedAt", ev.Step.TurnStartedAt, "tool", ev.Step.Tool, "callId", ev.Step.CallID,
		"callStartedAt", ev.Step.StartedAt, "heldSuspension", suspended)
	charged := m.claim.Budgets.LaunchFailures
	end, err := m.replaceProcess(ctx, "the daemon's stall backstop ended a turn whose agent stopped stepping", ordinaryEnd,
		endStalled(ev.Bound, m.endState() == StateWorking))
	charged = m.claim.Budgets.LaunchFailures - charged
	if end.TellsOwner() && m.deps.StallBackstopped != nil && m.refusal == nil {
		stop := StallBackstopStop{Step: ev.Step, LastStep: last, Bound: ev.Bound, End: end,
			StopUnconfirmed: m.stopUnconfirmed, LaunchFailures: charged}
		if end == EndRelaunchParked {
			stop.WakeDue = m.wake.due()
		}
		m.deps.StallBackstopped(m.current(), stop)
	}
	m.log.Info("supervise: the stall backstop's end of the stalled turn", "end", end)
	return err
}

const noProcessRecorded = "no process the claim records"

func backstopStall(m *Machine, ctx context.Context, ev Event) error {
	return m.backstopStalledTurn(ctx, ev.(StallBackstop))
}
