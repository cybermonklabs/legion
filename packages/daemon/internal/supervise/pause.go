package supervise

// The project's pause (dispatch://INFRA-3759): what a machine does while the daemon's project is
// paused, as the plan's decisions say it. Four things, each written once, here:
//
//   - The gate (decision 7): a launch of a claim that is not the controller's runs nothing while
//     the project is paused: at the wake gate (reserveWake), at a parked wake's turn (wakeNow), at
//     a dropped wake taken up again (reparkWake), after a try's write (launchTries, pauseHeldTry),
//     and at the grant of a start parked at its issue pod's gate (podStartDue), each through
//     pauseGate. It is held on the machine with no timer, keeping the turn the pacing let it out
//     on before the gate held it, if any (wake.paid), and the machine stops the claim for the
//     pause in its next decision (TimerPause, pauseStopDue), with a launch owed.
//   - The task gate (decision 8): no task is sent to such a claim while the project is paused
//     (sendPending, pauseHolds).
//   - The stop transaction (decision 6): a suspension a pause asked for (RequestSuspend.Pause)
//     ends in a claim write through Deps.PauseStopped, which writes the pause's records with the
//     claim (persistStop). One that fails is owed on the owed mark (owedClaimWrite.stops), and
//     every write of the claim goes through it until one lands (putStops).
//   - The holds (decision 5): a pause's held suspension survives a start while its pause is open
//     (StartedBy), a later pause's request takes it over (holdSuspension), and once its pause has
//     ended it is dropped at the start of the claim's next decision, before anything of that
//     decision reads it (dropEndedPauseHold); the resume's event (ResumePause) is such a decision.

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// pauseHolds is the open pause that holds this claim's launches and tasks, and whether one does:
// the daemon's project is paused (Deps.Paused) and the claim is not the controller's
// (claim.IsController), which is the one role a pause never holds. A claim of another project's
// issue, which the operator's spawn makes under the daemon's own project token, is a session this
// daemon runs, so the pause holds it as it holds every other claim.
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

// launchMet is whether a launch of the claim waits on the machine now: a wake parked in the pacing,
// held by the pause's gate or waiting at its issue pod's gate (Machine.wake), or a relaunch waiting
// its retry (Machine.relaunch). A pause's stop that meets one owes the role that launch
// (PauseStop.LaunchOwed), and it is read before the stop lets the process go, which drops both
// (letGo).
func (m *Machine) launchMet() bool { return m.wake != nil || m.relaunch != nil }

// pauseGate is the gate's hold of a launch while the project is paused (decision 7), reached from
// the wake gate before its exempt return (reserveWake), from a parked wake's turn (wakeNow), from a
// dropped wake taken up again (reparkWake), from a try the pause met after its write (launchTries,
// pauseHeldTry), and from the grant of a start parked at its issue pod's gate (podStartDue). The
// launch runs nothing, takes no place in the pacing — it keeps the turn the pacing let it out on
// before the gate held it (wake.paid) — and arms no retry: it waits on the machine as a parked
// wake does (waitOnMachine), with no timer and no moment (wake.pause). A claim that records no
// process is written launching and persisted, so a restart finds a launch to relaunch, which meets
// the gate again (relaunchUnfinished in internal/daemon); one whose process runs keeps its state,
// since the launch held is to replace that process.
//
// A launch of the stale-plugin lane keeps the credit of the refresh gate it was admitted on while
// this gate holds it, since that launch is still owed (laneLaunchOwed): the pause's stop that
// drops the wake gives the credit back as its decision ends, and the let-out takes the wake into
// the pacing, or runs it, with that same credit (pauseStopDue, letOutHeldLaunch, endRefreshLane).
//
// The decision ends in a state its own row names (Handle). A suspension made inside it would not:
// no row that launches names suspended, and the hold that would excuse it is read before the row
// acts. So the claim's stop is posted for its next decision (TimerPause, armed at once), as the
// machine posts itself every event it owes itself, and is made there (pauseStopDue). A report
// that finds the process running before that stop lands, over a death whose relaunch this gate
// holds, drops that launch and the stop with it (judge, dropOutlivedRelaunch).
func (m *Machine) pauseGate(ctx context.Context, waiting *wake, pause int64) error {
	waiting.pause = pause
	m.disarm(TimerWake)
	m.arm(TimerPause, 0, "")
	m.log.Info("supervise: the project is paused; its gate holds this claim's launch, and the claim's session is ended for the pause",
		"pause", pause, "kind", waiting.kind, "state", m.claim.State)
	return m.waitOnMachine(ctx, waiting)
}

// pauseHeldTry is a try the project's pause meets after its write (launchTries): it stops the
// process its launch let go, as a try that parks at its issue pod's gate does (stopLetGo), so that
// process does not run unrecorded through the pause, and the pause's gate holds the try's wake
// (heldTryWake), which stops the claim for the pause in its next decision, a launch owed
// (pauseStopDue). A pause that ends before that stop lets the wake out, and its run is a fresh try
// of the same launch (letOutHeldLaunch). The wake carries no park, so no boot token goes with it.
func (m *Machine) pauseHeldTry(ctx context.Context, l launchTry, pause int64) error {
	m.stopLetGo(ctx, "the project's pause to end")
	return m.pauseGate(ctx, m.heldTryWake(l, ""), pause)
}

// pauseStopDue is the gate's own stop (TimerPause): the machine posting itself the suspension of
// the claim whose launch the pause's gate held (decision 7) — By released, the pause's id, and a
// deadline of now. It meets the claim as the pause's own stop meets a parked wake: a claim that
// records no process is stopped at once (holdSuspendUntilReady), and so is one whose process is
// registered, ready or idle (suspend) or still booting, since the launch the gate holds was to
// replace that process and a hold until ready would protect a process nothing wants; a claim in a
// turn — the stall backstop's case — is held to the deadline of now and stopped mid-turn, its
// task taken back interrupted (holdSuspension, suspendAtTimeout). Each ends in the pause's stop
// transaction with a launch owed, since the held launch waits on the machine until the stop
// lets it go (suspendedFor, launchMet). A stop that fails with the launch still held is posted
// again at the probe interval; one that stopped the process and whose write failed owes the
// write instead (persistStop).
//
// The pause it stops for is the open one when it runs. A launch held for a pause that has ended
// by then, with no pause open, goes to the wake pacing rather than stopping the claim
// (letOutHeldLaunch); one held for a pause that a later pause has followed is stopped for the
// later one. The flag is read again where the stop is decided (suspendRequest), so a resume that
// clears it between the two reads leaves a stop that stops nothing (ErrPauseEnded): the stop is
// posted again at once, and that decision lets the launch out, unless the resume's event has
// already (resumePause).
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
	m.log.Info("supervise: the project is paused and its gate held this claim's launch; ending the claim's session",
		"pause", pause, "state", m.claim.State, "process", m.claim.Locator != nil)
	if m.claim.State == StateWorking {
		if err := m.interrupted(ctx, "the project's pause ended the claim's session, whose relaunch its gate held", ordinaryEnd); err != nil {
			m.arm(TimerPause, m.deps.Timeouts.Probe, "")
			return fmt.Errorf("take back the task of %s before the pause's end of its session: %w", m.claim.Token, err)
		}
	}
	if _, holds := m.pauseHolds(); !holds {
		m.log.Info("supervise: the pause ended before the gate's end of this claim; the launch goes to the wake pacing",
			"pause", pause, "kind", waiting.kind)
		return m.letOutHeldLaunch(ctx)
	}
	if err := m.endNow(ctx, daemonEnd); err != nil {
		if m.wake == waiting {
			m.arm(TimerPause, m.deps.Timeouts.Probe, "")
		}
		return err
	}
	return nil
}

// letOutHeldLaunch takes the launch the pause's gate holds into the wake pacing once the pause it
// was held for has ended (decision 7): it joins the queue its claim's class names (WakeQueue), or
// takes back the position a suspension or stop kept for the claim's launch (placeFor), and its
// TimerWake is bound to that place, exactly as the wake gate parks a launch (reserveWake, bindWake,
// waitOnMachine). A launch the pacer lets out at once runs now, and the daemon is told that let-out
// (wakeLetOut, decision 14); one that waits is told to the daemon as waiting when this decision
// ends (tellWakeQueue) and of its let-out at its turn (wakeNow). A daemon whose pacing is off runs
// it now, unpaced. A launch that had its turn from the pacing before the pause's gate held it
// (wake.paid) runs now with no place of its own: a wake the pacing let out, whose turn met the
// pause, writes its one wake line now, reporting the whole of its hold from its join (runWake), and
// one that passed the wake gate wrote its line there (wake.ran). Its callers are the gate's own
// stop finding no pause open (pauseStopDue) and the resume's event (resumePause).
//
// A launch of the stale-plugin lane goes out with the refresh credit it kept through the hold, so
// the wake this puts in the pacing is one the refresh gate admitted, and a launch this runs now
// gives the credit back as its decision ends unless it leaves itself still owed (laneLaunchOwed,
// endRefreshLane).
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
		// A place whose turn came before the bind waited a turn: it writes the join line it would
		// have written parked, from the pacer's own record of the join, so the run line names the
		// due time that join was given (wakeQueued, runWake). One the burst let out at its join
		// waited nothing and writes its run line alone.
		if waiting.place.Joined().Waited {
			m.wakeQueued(waiting, "the project's pause ended and the launch it held joined the pacing, and its turn came before it was bound")
		}
		return m.runWake(ctx, waiting, true)
	}
	waiting.joined = waiting.place.JoinedAt()
	m.wakeQueued(waiting, "the project's pause ended and the launch it held joined the pacing")
	return m.waitOnMachine(ctx, waiting)
}

// resumePause is the resume's event (ResumePause): what this claim holds of the pause that ended
// goes, and nothing of any other pause. A suspension held for that pause has gone already, at the
// start of this decision (dropEndedPauseHold), so a role in a turn runs on and a launch held until
// ready goes ahead; a launch the gate held for it goes to the wake pacing, or is stopped for a
// later pause that holds the project by now (pauseStopDue); and the task the claim holds is sent
// where it may now go, which is the daemon's step of handing each role its held task at the
// resume (decision 22).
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
