package supervise

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

var ErrRetryOwedRelaunch = errors.New("retry the relaunch owed")

func (m *Machine) pauseHolds() (int64, bool) {
	return pauseHolding(&m.deps, claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree))
}

func pauseHolding(deps *Deps, controller bool) (int64, bool) {
	paused := deps.Paused
	if controller {
		paused = deps.PausedController
	}
	if paused == nil {
		return 0, false
	}
	pause, open := paused()
	return pause, open && pause > 0
}

func (m *Machine) readBootRelaunch(ctx context.Context) (bool, error) {
	c := &m.claim
	if c.State != StateQueued || c.Locator != nil || c.Over || c.StopHolds() || c.BootRelaunchCancelled {
		return false, nil
	}
	reading, cancel := m.bounded(ctx)
	defer cancel()
	row, found, err := m.deps.Store.ReadClaim(reading, c.Token)
	if err != nil {
		return false, fmt.Errorf("%w: read claim %s: %w", ErrRetryOwedRelaunch, c.Token, err)
	}
	c.BootRelaunchOwed = found && row.Generation == c.Generation && row.State == StateQueued && row.Locator == nil &&
		!row.Over && !row.StopHolds() && row.BootRelaunchOwed
	return c.BootRelaunchOwed, nil
}

func (m *Machine) launchMet() bool { return m.wake != nil || m.relaunch != nil }

func (m *Machine) pauseGate(ctx context.Context, waiting *wake, pause int64) error {
	waiting.pause = pause
	m.disarm(TimerWake)
	m.arm(TimerPause, 0, "")
	m.log.Info("supervise: the project is paused; its gate holds this claim's launch, and the claim's session is ended for the pause",
		"pause", pause, "kind", waiting.kind, "state", m.claim.State)
	return m.waitOnMachine(ctx, waiting)
}

func (m *Machine) pauseHeldTry(ctx context.Context, l launchTry, pause int64) error {
	m.stopLetGo(ctx, "the project's pause to end")
	return m.pauseGate(ctx, m.heldTryWake(l, ""), pause)
}

func pauseStopDue(m *Machine, ctx context.Context, _ Event) error {
	waiting := m.wake
	if waiting == nil {
		return m.endCutShortAgain(ctx)
	}
	if waiting.pause == 0 {
		return nil
	}
	pause, holds := m.pauseHolds()
	if !holds {
		m.log.Info("supervise: the pause the gate held this claim's launch for has ended; the launch goes to the wake pacing",
			"pause", waiting.pause, "kind", waiting.kind)
		return m.letOutHeldLaunch(ctx)
	}
	waiting.pause = pause
	m.log.Info("supervise: the project is paused and its gate held this claim's launch; ending the claim's session",
		"pause", pause, "state", m.claim.State, "process", m.claim.Locator != nil)
	if m.claim.State == StateWorking {
		if err := m.interrupted(ctx, "the project's pause ended the claim's session, whose relaunch its gate held", ordinaryEnd); err != nil {
			m.arm(TimerPause, m.deps.Timeouts.Probe, "")
			return fmt.Errorf("take back the task of %s before the pause's end of its session: %w", m.claim.Token, err)
		}
	}
	restorePauseOwed := m.savePauseOwed()
	owed := m.owePauseLaunch(ctx, pause)
	if _, holds := m.pauseHolds(); !holds {
		m.log.Info("supervise: the pause ended before the gate's end of this claim; the launch goes to the wake pacing",
			"pause", pause, "kind", waiting.kind)
		restorePauseOwed()
		return m.letOutHeldLaunch(ctx)
	}
	if errors.Is(owed, ErrPauseEnded) {
		m.log.Info("supervise: the store's pause has ended, and the daemon's pause flag still holds it; the gate keeps this claim's launch until the flag follows the store",
			"pause", pause, "kind", waiting.kind, "retry", m.deps.Timeouts.Probe)
		m.arm(TimerPause, m.deps.Timeouts.Probe, "")
		return nil
	}
	if owed != nil {
		m.arm(TimerPause, m.deps.Timeouts.Probe, "")
		return owed
	}
	m.askEnd(daemonAsked("pause", "the project is paused, and its gate held the claim's launch"))
	if err := m.endNow(ctx, daemonEnd, false, restorePauseOwed); err != nil {
		if m.wake == waiting {
			m.arm(TimerPause, m.deps.Timeouts.Probe, "")
		}
		return err
	}
	return nil
}

func (m *Machine) owePauseLaunch(ctx context.Context, pause int64) error {
	if m.deps.PauseLaunchOwed == nil || claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree) {
		return nil
	}
	if m.deps.PauseStands != nil {
		checking, cancel := m.bounded(ctx)
		defer cancel()
		if err := m.deps.PauseStands(checking, pause); err != nil {
			return fmt.Errorf("record that pause %d owes %s its launch: %w", pause, m.claim.Token, err)
		}
	}
	live := m.claim.Locator != nil && m.claim.ProcessEndedAt().IsZero() && !m.processGone
	m.setPauseOwed(pause, live)
	return nil
}

func (m *Machine) setPauseOwed(pause int64, stopped bool) {
	m.pauseOwedProcess = stopped || m.pauseOwedProcess && m.pauseOwed == pause
	m.pauseOwed = pause
}

func (m *Machine) savePauseOwed() func() {
	pause, stopped := m.pauseOwed, m.pauseOwedProcess
	return func() { m.pauseOwed, m.pauseOwedProcess = pause, stopped }
}

func (m *Machine) owesNoPauseLaunch() { m.pauseOwed, m.pauseOwedProcess = 0, false }

func (m *Machine) withPauseOwed(write func(context.Context) error) func(context.Context) error {
	pause := m.pauseOwed
	if pause == 0 || m.claim.State != StateQueued || m.deps.PauseLaunchOwed == nil {
		return write
	}
	c, process := StoredClaim(m.claim), m.pauseOwedProcess
	return func(ctx context.Context) error {
		if err := m.deps.PauseLaunchOwed(ctx, c, pause, process, write); err != nil {
			return err
		}
		m.owesNoPauseLaunch()
		m.log.Info("supervise: the launch owed by the pause was recorded with the claim's end", "pause", pause)
		return nil
	}
}

func (m *Machine) letOutHeldLaunch(ctx context.Context) error {
	waiting := m.wake
	waiting.pause = 0
	m.disarm(TimerPause)
	if waiting.paid {
		m.wake = nil
		return m.runWake(ctx, waiting, true)
	}
	now := m.deps.Clock.Now()
	if !gatePaces(&m.deps, claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree)) {
		waiting.joined = now
		m.wake = nil
		return m.runWake(ctx, waiting, false)
	}
	waiting.place, waiting.paid = m.placeFor(nil, now), true
	if let, out := m.bindWake(waiting.place); out {
		waiting.joined = let.JoinedAt
		m.wake = nil
		m.endKeptPlace()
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

func (m *Machine) endKeptPlace() {
	m.keptPlace = wakepace.KeptPlace{}
}
