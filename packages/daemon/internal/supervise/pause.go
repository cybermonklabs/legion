package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// PauseRoleStoppedMessage is the line the machine writes once a project pause's stop transaction
// has landed (decision 23): the claim, which the machine's logger carries, the pause (`pause`) and
// whether the role is owed a launch at the resume (`launch_owed`). It is written once per stop,
// by whichever claim write landed it (persistStop, putStops), and pinned because the daemon's
// tests and the production check read it whole.
const PauseRoleStoppedMessage = "pause: a role stopped"

// PauseStop is what a project pause's stop transaction is handed beside the claim
// (Deps.PauseStopped).
type PauseStop struct {
	Pause      int64
	LaunchOwed bool
	PodUID     string
	At         time.Time
}

func (m *Machine) pauseHolds() (int64, bool) {
	return PauseHolding(m.deps.Paused, claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree))
}

// PauseHolding is pauseHolds' rule, for a claim that is the project controller's or not: the open
// pause paused (Deps.Paused) names, and whether one is open. It is apart from the machine so the
// rule that says whether the gate paces a launch reads it too (PacedLaunch), and so does the
// outbox's wake of a claim its own exit suspended, which is never the controller's
// (internal/daemon's exitWake).
func PauseHolding(paused func() (int64, bool), controller bool) (int64, bool) {
	if paused == nil || controller {
		return 0, false
	}
	pause, open := paused()
	return pause, open && pause > 0
}

func (m *Machine) pauseOpen(pause int64) bool {
	if m.deps.Paused == nil {
		return false
	}
	open, paused := m.deps.Paused()
	return paused && open == pause
}

func (m *Machine) pauseStopEnded(request RequestSuspend) bool {
	return request.Pause != 0 && !m.pauseOpen(request.Pause)
}

func (m *Machine) startCutShort() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startStopped && m.launchRecordsNoProcess()
}

func (m *Machine) dropEndedPauseHold() {
	if m.held == nil || m.held.Pause == 0 || m.pauseOpen(m.held.Pause) {
		return
	}
	m.log.Info("supervise: the held suspension's pause has ended; it is dropped rather than run",
		"pause", m.held.Pause, "reason", m.held.Reason)
	m.dropHeld()
}

func (m *Machine) launchMet() bool { return m.wake != nil || m.relaunch != nil }

func (m *Machine) holdsTask() bool {
	p := m.claim.Pending
	return p != nil && p.ConfirmedAt.IsZero()
}

func (m *Machine) pauseGate(ctx context.Context, waiting *wake, pause int64) error {
	waiting.pause = pause
	m.disarm(TimerWake)
	m.arm(TimerPause, 0, "")
	m.log.Info("supervise: the project is paused; its gate holds this claim's launch, and the claim is stopped for the pause",
		"pause", pause, "kind", waiting.kind, "state", m.claim.State)
	return m.waitOnMachine(ctx, waiting)
}

func (m *Machine) pauseHeldTry(ctx context.Context, l launchTry, pause int64) error {
	m.stopLetGo(ctx, "the project's pause to end")
	return m.pauseGate(ctx, m.heldTryWake(l, ""), pause)
}

func pauseStopDue(m *Machine, ctx context.Context, _ Event) error {
	waiting := m.wake
	if waiting == nil || waiting.pause == 0 {
		return nil
	}
	pause, holds := m.pauseHolds()
	if !holds {
		m.log.Info("supervise: the pause the gate held this claim's launch for has ended; the launch goes to the wake pacing",
			"pause", waiting.pause, "kind", waiting.kind)
		return m.letOutHeldLaunch(ctx)
	}
	waiting.pause = pause
	request := RequestSuspend{Claim: m.claim.Token, By: SuspendedByReleased, Pause: pause, Deadline: m.deps.Clock.Now(),
		Reason: fmt.Sprintf("the project is paused (pause %d) and its gate held this claim's launch", pause)}
	var err error
	switch {
	case m.claim.State == StateWorking:
		err = holdSuspension(m, ctx, request)
	case m.claim.Locator == nil:
		err = holdSuspendUntilReady(m, ctx, request)
	default:
		err = suspend(m, ctx, request)
	}
	if err == nil || errors.Is(err, ErrSuspendHeld) {
		return nil
	}
	if errors.Is(err, ErrPauseEnded) {
		m.arm(TimerPause, 0, "")
		return nil
	}
	if m.wake == waiting {
		m.arm(TimerPause, m.deps.Timeouts.Probe, "")
	}
	return err
}

func (m *Machine) letOutHeldLaunch(ctx context.Context) error {
	waiting := m.wake
	waiting.pause = 0
	m.disarm(TimerPause)
	if waiting.paid {
		m.wake = nil
		return m.runWake(ctx, waiting, true)
	}
	pacer := m.deps.WakePace.Pacer
	now := m.deps.Clock.Now()
	if pacer == nil {
		waiting.joined = now
		m.wake = nil
		return m.runWake(ctx, waiting, false)
	}
	waiting.place, waiting.paid = m.placeFor(nil, now), true
	if let, out := m.bindWake(waiting.place); out {
		waiting.joined = let.JoinedAt
		m.wake = nil
		m.wakeLetOut(let.At)
		if waiting.place.Joined().Waited {
			m.wakeQueued(waiting, "the project's pause ended and the launch it held joined the pacing, and its turn came before it was bound")
		}
		return m.runWake(ctx, waiting, true)
	}
	waiting.joined = waiting.place.JoinedAt()
	m.wakeQueued(waiting, "the project's pause ended and the launch it held joined the pacing")
	return m.waitOnMachine(ctx, waiting)
}

func resumePause(m *Machine, ctx context.Context, ev Event) error {
	pause := ev.(ResumePause).Pause
	if pause <= 0 {
		return fmt.Errorf("supervise: the resume reaching %s names pause %d, which is no pause's id", m.claim.Token, pause)
	}
	if w := m.wake; w != nil && w.pause == pause {
		if _, holds := m.pauseHolds(); holds {
			m.arm(TimerPause, 0, "")
		} else if err := m.letOutHeldLaunch(ctx); err != nil {
			return err
		}
	}
	return m.sendPending(ctx)
}

func (m *Machine) persistStop(ctx context.Context, stop PauseStop) error {
	if m.deps.PauseStopped == nil {
		return m.persist(ctx)
	}
	if m.owedWrite != nil {
		m.owedWrite.stops = oweStop(m.owedWrite.stops, stop)
		return m.persist(ctx)
	}
	c, carried := m.stored(), m.carriesPending()
	if carried {
		pending := *m.claim.Pending
		c.Pending = &pending
	}
	written := m.putStop(ctx, c, stop)
	err := m.claimWriteFailed("PauseStopped", written)
	if m.owedWrite != nil {
		m.owedWrite.stops = []PauseStop{stop}
	}
	m.publishAnswered(written)
	m.recorded(ctx, written)
	if err == nil && carried {
		m.wroteCarried()
	}
	return err
}

func oweStop(stops []PauseStop, stop PauseStop) []PauseStop {
	for i := range stops {
		if stops[i].Pause == stop.Pause {
			stops[i].LaunchOwed = stops[i].LaunchOwed || stop.LaunchOwed
			if stops[i].PodUID == "" {
				stops[i].PodUID = stop.PodUID
			}
			return stops
		}
	}
	return append(stops, stop)
}

func (m *Machine) owedStops() []PauseStop {
	if m.owedWrite == nil {
		return nil
	}
	return m.owedWrite.stops
}

// OwedPauseStops is the pause stops the machine owes the store as it last published them
// (ClaimView.OwedStops), oldest first and nil for none: a copy, read without waiting on the
// decision in flight, as View is, so the daemon's checks of a pod's holds may read it while that
// decision waits on them.
func (m *Machine) OwedPauseStops() []PauseStop {
	return slices.Clone(m.view.Load().OwedStops)
}

func (m *Machine) putStop(ctx context.Context, c Claim, stop PauseStop) error {
	if c.Pending != nil {
		pending := *c.Pending
		pending.ShimRecord = m.shimRecord(pending)
		c.Pending = &pending
	}
	stop.LaunchOwed = stop.LaunchOwed || m.holdsTask()
	if err := m.writeClaim(ctx, func(ctx context.Context) error { return m.deps.PauseStopped(ctx, c, stop) }); err != nil {
		return err
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState = c.State
	m.log.Info(PauseRoleStoppedMessage, "pause", stop.Pause, "launch_owed", stop.LaunchOwed)
	return nil
}

func (m *Machine) putStops(ctx context.Context, c Claim) error {
	for len(m.owedWrite.stops) > 0 {
		if err := m.putStop(ctx, c, m.owedWrite.stops[0]); err != nil {
			return err
		}
		m.owedWrite.stops = m.owedWrite.stops[1:]
	}
	m.settleOwedWrite(ctx, "PauseStopped")
	return nil
}

func (m *Machine) stopWaitsForResult() bool {
	return m.held != nil && m.held.Pause != 0 && m.resultPending()
}

func (m *Machine) pauseHoldAtResult() bool {
	return m.claim.State == StateIdle && m.held != nil && m.held.Pause != 0
}

func (m *Machine) stopAtResult(ctx context.Context) error {
	if !m.pauseHoldAtResult() {
		return nil
	}
	return m.suspendHeld(ctx)
}

func (m *Machine) wakeLetOut(at time.Time) {
	m.keptPlace = wakepace.KeptPlace{}
	m.tellWaitEnded(at)
}

func (m *Machine) tellWaitEnded(at time.Time) {
	m.queueTold = false
	if m.deps.WakeLetOut != nil {
		m.deps.WakeLetOut(m.claim.Token, m.claim.Issue, m.claim.Role, at)
	}
}

func (m *Machine) tellWakeQueue() {
	queued := m.pacedWake() != nil
	switch {
	case queued && !m.queueTold:
		m.queueTold = true
		if m.deps.WakeQueued != nil {
			m.deps.WakeQueued(m.claim.Token, m.claim.Issue, m.claim.Role)
		}
	case !queued && m.queueTold:
		m.tellWaitEnded(m.deps.Clock.Now())
	}
}
