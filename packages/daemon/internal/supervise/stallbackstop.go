package supervise

import (
	"context"
	"time"
)

// LastStep is the moment the claim's agent was last known to be moving: the last step the daemon
// received, or the turn's own start where the agent has sent no step since that turn began. It is
// the zero time for a claim whose record holds neither, which is a claim nothing may be judged
// from — the daemon reads this record and guesses nothing (INFRA-1274's backstop).
//
// The two are compared rather than the call's own times read, because the record is never
// cleared: after a recovery the call it names is the one that was open when the agent stopped, so
// a turn begun since is younger than the step before it, and the later of the two is what says
// when this claim last moved.
func (s StepRecord) LastStep() time.Time {
	if s.At.Before(s.TurnStartedAt) {
		return s.TurnStartedAt
	}
	return s.At
}

// StallBackstopStop is what the daemon's stall backstop did to one claim, told to the daemon
// once the machine has done it (Deps.StallBackstopped, the daemon's stallBackstopped): the
// record the request carried, the moment the machine judged from, the bound it passed, the
// end the machine reached — relaunched, the relaunch parked on the wake pacing, the relaunch
// waiting at its issue pod's gate, the relaunch still to make, suspended, or the claim failed
// (ProcessEnd) — the moment a parked launch's turn comes, whether the process that end let go was
// left possibly running, and what the replacement charged the claim on its way to that end. The
// owner's notice is written from this and not from what the sweep asked for, because the sweep
// asks over claims it read before the decision and the machine can answer by leaving the turn
// exactly as it stands.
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
	last := m.claim.Step.LastStep()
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
