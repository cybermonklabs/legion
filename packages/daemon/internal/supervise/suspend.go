package supervise

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ErrSuspendHeld answers a suspension that arrived while the claim's agent is in a turn: the
// machine holds it and suspends the claim itself (holdSuspension). It is not a refusal. A caller
// that keeps the request durably asks again, and the claim answers nil once it is suspended.
var ErrSuspendHeld = wait.New("the suspension is held for the agent's turn to end")

// ErrPauseEnded answers a project pause's stop (RequestSuspend.Pause) that reaches its claim once
// that pause is no longer the open one (Deps.Paused): the pause the stop names has ended, so
// nothing was stopped. The resume ended it between the stop's ask and the machine's decision —
// the `pause_stop` executor read the pause open, and the resume committed before its Handle was
// decided — or a later pause followed it, which asks its own stop. It is not a refusal: the
// stop's asker is answered that its pause no longer asks anything (suspendRequest).
var ErrPauseEnded = errors.New("the pause this stop names has ended, so nothing was stopped")

// suspend stops the process and keeps the session. The daemon's own suspension ends the claim's
// phase (the workflow suspends a worker only when its issue closes or its run is over), so a task
// queued for a phase and still pending unconfirmed (acknowledged and then refused, or lost to the
// transport) is retired with it (settle): the next resume is started with its new phase's task,
// never handed the finished one's. A task of no phase — an operator's own, an architect's — is
// not the workflow's to end, and neither is the phase task of a claim whose idle pod was released
// or that the project release stopped: neither suspension ends a phase, and the wake that brings
// the pod back, or the next boot's start, resumes the claim with the task it kept
// (SuspendSource.RetiresPhaseTask).
func suspend(m *Machine, ctx context.Context, ev Event) error {
	request, err := suspendRequest(m, ev)
	if err != nil {
		return err
	}
	return m.suspendNow(ctx, request, false)
}

// holdSuspension is a suspension that arrives while the agent is in a turn, and this is the one
// statement of what a held suspension (Machine.held) does.
//
// A worker's issue can close, or an operator suspend it, while it is in a turn: the production
// check's sign-off, say, arriving while the implementer's report of the check is still a tool call
// inside that turn, or an architect's own sign-off moving its tree into linger. Stopping the
// process at once would cut that call off before Oh My Pi writes its result, and a session resumed
// from that transcript holds a report with no answer. So the suspension is held:
//
//   - It runs when the turn ends (turnEnded), or at its deadline if the turn has not ended by then
//     (TimerSuspend, suspendAtTimeout). The operator's suspension and the controller's each have
//     one at the stop timeout from its arrival: an operator stopping the process — to drain the
//     daemon, say — needs the stop bounded. The daemon's own suspension has none unless it names
//     one (RequestSuspend.Deadline), and waits for the turn however long it takes: the tree's
//     linger close or the child's close as done ends the process otherwise. Asked again
//     meanwhile, it is the same hold, under one rule: a request can only move the deadline
//     earlier, and one that outranks the hold takes it over (suspensionRank), from then on its own:
//     a suspension that holds (SuspendSource.Holds: an operator's or the controller's), and a step
//     preparation's, which does not hold but takes a weaker hold over to carry its mark. The held
//     mark follows the request by the rank rule (stepMark). Until the deadline the agent keeps its
//     process and its capability.
//   - A stop the runtime refuses keeps it held and tries again every probe interval (suspendHeld),
//     so the deadline bounds the wait only while the runtime can stop the process. A claim
//     whose turn ended stays idle meanwhile and is handed nothing (sendPending); a turn it starts
//     anyway is cut off at the next try.
//   - A process that dies first, or is found at a stale address (repoint), leaves the claim
//     suspended, charged nothing (endHeld). A prompt retirement meanwhile is the held stop itself
//     (suspendHeld), charged nothing.
//   - A start run against the claim drops a daemon's hold (StartedBy); one a suspension that holds
//     — the operator's or the controller's — holds waits instead, and a project pause's
//     hold whose pause is still the open one stays. Every other end of the process drops it
//     with the process (letGo).
//   - A project pause's hold (RequestSuspend.Pause) whose pause has ended is dropped at the start
//     of the claim's next decision instead of run (dropEndedPauseHold), the resume's event
//     (ResumePause) among them. A pause's request that reaches a claim whose suspension is already
//     held writes its own pause's id on a released hold — the idle release's, or an earlier
//     pause's — so that hold fires for the open pause; a held suspension of the daemon's, the
//     operator's or the controller's keeps its own source and reason. A request of the operator or
//     the controller that takes a pause's hold over clears its pause, so the pause's end drops
//     that hold no more.
//   - It lives in memory only. A restart forgets it, so whoever holds the request asks again: the
//     outbox retries its suspend row until the claim answers nil. A restart starts the operator's
//     stop timeout over; a deadline the daemon names is a time, so it holds as named.
//   - It is the one thing that lets a row end in suspended without naming that state (Handle).
//
// One claim stored working is not held for here: the one no process stands behind, whose last
// report of the process it records found it gone and whose relaunch never ran (processGone,
// Claim.ProcessGone, which states the two windows that leave one). A hold protects a turn and a
// process, and that claim has neither — the turn the dead process was running ended with it, and
// there is nothing left to cut off — so its suspension is decided where it arrives, exactly as
// the suspension of a claim whose paced wake waits over no process is (holdSuspendUntilReady).
// Held instead, it would wait for a turn that will never end: an operator's stop timeout long,
// and for ever for a daemon's suspension that names no deadline, over a claim nothing will
// relaunch. That is the one path out of this row that ends in suspended by naming it, which is
// why the row names StateSuspended among its destinations (Handle, table.go).
//
// It answers ErrSuspendHeld, except to a suspension that may not be held
// (RequestSuspend.NeverHold), which it refuses before it records anything.
func holdSuspension(m *Machine, ctx context.Context, ev Event) error {
	request, err := suspendRequest(m, ev)
	if err != nil {
		return err
	}
	// Read before the refusal below and before anything is recorded, because this claim is the
	// one the recovery that posts a suspension it will not have held reaches (api's
	// suspendForFreshSession): refused here, the claim it is asked over would stand working over
	// its dead process with no door left. A claim recording no process at all is left to that
	// refusal: nothing was read of a process it does not have, and no process means no stop to
	// make. A launch waiting its paced turn owns the process it waits over (launchWaits), and a
	// compaction in flight is a claim whose session Oh My Pi is writing a summary of, which the
	// compaction's own end gives back (compactEnded): neither is this row's to end.
	if m.claim.Locator != nil && m.processGone && !m.launchWaits() && m.compacting == nil {
		m.log.Info("supervise: a suspension reached a claim stored working over a process the daemon found gone; deciding it here",
			"reason", request.Reason, "by", request.By, "incarnation", m.claim.Locator.Incarnation)
		return m.suspendOverADeadProcess(ctx, request)
	}
	// suspendRequest may return in the request's place a held suspension that outranks it (outranks),
	// so the flag and the deadline below are read from the asker's own request (ev), not from that
	// returned one: the outranking hold must not lend its stop timeout to a request, nor must a
	// request whose asker reports a refusal as nothing happening be held.
	if ev.(RequestSuspend).NeverHold {
		return &RefusedError{State: m.claim.State, Request: "suspend",
			Reason: "the claim's agent is in a turn, and this suspension is not one that is held for the turn's end"}
	}
	deadline := ev.(RequestSuspend).Deadline
	if ev.(RequestSuspend).By.Holds() {
		deadline = m.deps.Clock.Now().Add(m.deps.Timeouts.Stop)
	}
	// The hold keeps the request's word that the claim holds no name it records
	// (RequestSuspend.sessionNotHeld), and a request that takes it over sets that word to its own.
	switch {
	case m.held == nil:
		m.held, m.heldLaunch = &RequestSuspend{Claim: request.Claim, Reason: request.Reason, By: request.By, Pause: request.Pause,
			sessionNotHeld: request.sessionNotHeld}, false
		m.log.Info("supervise: the suspension is held for the agent's turn to end", "reason", request.Reason, "by", request.By)
	case request.outranks(*m.held):
		m.log.Info("supervise: a suspension that outranks the held suspension takes it over", "reason", request.Reason,
			"by", request.By, "held", m.held.Reason, "heldBy", m.held.By)
		m.held.By, m.held.Reason, m.held.Pause, m.held.sessionNotHeld = request.By, request.Reason, 0, request.sessionNotHeld
	case request.Pause != 0 && m.held.By == SuspendedByReleased:
		m.log.Info("supervise: the project's pause takes the held suspension over", "pause", request.Pause,
			"heldPause", m.held.Pause, "held", m.held.Reason)
		m.held.Pause, m.held.Reason, m.held.sessionNotHeld = request.Pause, request.Reason, request.sessionNotHeld
	}
	// The held suspension's mark follows this request by the rank rule (stepMark).
	m.held.StepSuspend = stepMark(m.held.By, m.held.StepSuspend, request)
	// The held deadline only moves earlier, and the timer is re-armed only when that deadline comes
	// before the one already armed: a stop the runtime refused is retried at the probe interval
	// (suspendHeld), and a deadline later than that retry must not push it back.
	if !deadline.IsZero() && (m.held.Deadline.IsZero() || deadline.Before(m.held.Deadline)) {
		m.held.Deadline = deadline
		if a, ok := m.timers[TimerSuspend]; !ok || deadline.Before(a.due) {
			m.armAt(TimerSuspend, deadline, "")
			m.log.Info("supervise: the held suspension stops the agent at its deadline if its turn has not ended", "deadline", deadline, "by", m.held.By)
		}
	}
	return ErrSuspendHeld
}

// holdSuspendUntilReady retains a suspend that reaches a rule-resuming launch after the rule
// changed the claim to launching. The old table ignored it, returning a conflict to an operator and
// dropping a daemon's linger or leave row. The hold survives launch and is run as soon as the agent
// says ready (ready), before the claim is published ready or takes a task. It answers
// ErrSuspendHeld so the operator sees 202 and a daemon row retries across a restart, except to a
// suspension that may not be held (RequestSuspend.NeverHold), which it refuses before it records
// anything: a claim read idle can be launching again by the time the request reaches the lock.
//
// A claim whose launch this very suspension stopped is suspended here and now instead: the
// suspension cancelled that start before it took the lock (Handle), so nothing of this claim is
// running and no ready will ever arrive to run a hold. The caller is answered that the claim is
// suspended, which is what it asked for, rather than a hold nothing would ever end. A launch
// waiting to be tried again (relaunchLater), which this suspension did not stop, keeps the hold:
// its retry runs it — but for the launch held for the hour of its claim's failed launches
// (waitOutLaunchFailures), whose retry is up to an hour out and which is decided here, as the
// paced wake below is and for its reasons.
//
// One claim here does not wait: the one whose paced wake is still waiting over no process at all,
// which the gate wrote launching and parked before it had launched anything (reserveWake,
// waitOnMachine). A hold protects a turn and a process, and this claim has neither — the launch
// its wake holds has not been made — so the suspension has nothing to wait for, and the wait is
// dear. A wave's queue is hundreds of claims let out at a few wakes a minute, so a claim far down
// it waits tens of minutes, and for that long both halves of R2 of dispatch://INFRA-976/spec fail:
// the claim does not "still decide" the suspend, since an operator's drain, a park or a tree close
// lands only at the wake's turn (wakeNow), and it loses it as well, since the hold lives in memory
// alone (holdSuspension) and an operator's suspend writes no outbox row — a restart inside those
// minutes forgets the drain while the claim stands persisted launching, and the boot relaunches
// the very claim the operator told it to drain (the daemon's launchUnfinished).
//
// So that suspension is decided where it arrives: the claim is suspended with the request's own
// source and reason and written (suspendedFor), which is why this row names StateSuspended among
// its destinations (Handle, which holds every row to its own destinations because nothing is held
// here). The wake goes with the process the claim never had (letGo clears it and disarms
// TimerWake), which gives its place in the pacing up: the place had drawn no token, so the turn it
// would have taken goes to the wake behind it, as a dropped wake's place does when the decision it
// was dropped for takes it up no more (placeTimer, reparkWake).
//
// A claim whose launch waits for its issue pod's start does not wait either (askPod, wake.park):
// the launch has let its process go and parked on the machine with no process started, waiting
// only for another role's session load, and a suspension, a release or a deletion of the pod
// never waits (dispatch://INFRA-5297). It is decided where it arrives by the same branch, and the
// suspension takes its start out of the pod's gate as a suspension at the end of its decision
// (suspended, endPodPark), where the launch writes that it was cut short.
//
// Nor does a claim whose launch waits out the hour of its failed launches with no process
// (waitOutLaunchFailures): it has no turn and no process for a hold to
// protect, and its retry is up to an hour out, so the suspension is decided where it arrives, and
// its let-go takes that retry with it (letGo).
//
// A claim whose process still runs is untouched by any of this. The gate left such a claim exactly
// as it stood (waitOnMachine), so its suspend is decided by the row of the state it still holds —
// and a launch that did start a process reaches the hold here as it always did, since that process
// is what the hold is for.
//
// A project pause's stop of a claim whose relaunch waits parked over the process it still records
// — one that died and whose relaunch the pacing parked before letting it go (the gate sits before
// letGo, launchAfter) — is decided where it arrives too: the parked relaunch is what the pause
// holds, and the process it records is the one that relaunch was to replace, so the process is
// stopped (letProcessGoFor) and the claim suspended now, with the parked launch owed, as the
// pause's gate stops a process it held a launch over (pauseStopDue). Held until a ready instead,
// the stop would land only at the wake's turn, which over a wave is tens of minutes out, and a
// restart inside them would forget it and leave the claim to the boot (decision 4 of
// dispatch://INFRA-3759's plan: a parked wake with no process is stopped at once).
//
// Each of them meets a launch, which a project pause's stop owes the role at the resume
// (PauseStop.LaunchOwed, decision 6 of dispatch://INFRA-3759's plan): the start this suspension
// cancelled, the wake parked over no process or over the process it would replace, and the launch
// the hold waits on until ready (Machine.heldLaunch).
//
// A hold already standing is replaced by the newest request, as it always was, with two
// exceptions that keep a stronger hold's own words: a released request — the idle release's or a
// pause's — leaves a held daemon's suspension its source and reason (a plain daemon hold the switch
// below keeps, a held step suspension suspendRequest returns unchanged before the switch), and
// the idle release's leaves a pause's hold its pause, so that hold still fires for the pause and is
// dropped once that pause ends (dropEndedPauseHold).
func holdSuspendUntilReady(m *Machine, ctx context.Context, ev Event) error {
	request, err := suspendRequest(m, ev)
	if err != nil {
		return err
	}
	if m.stoppedAStart() && m.launchRecordsNoProcess() {
		m.log.Info("supervise: the suspension stopped the claim's start, so it suspends the claim now", "reason", request.Reason, "by", request.By)
		return m.suspendedFor(ctx, request, true, stopOwed)
	}
	if ev.(RequestSuspend).NeverHold {
		return &RefusedError{State: m.claim.State, Request: "suspend",
			Reason: "the claim's launch has not registered, and this suspension is not one that is held for it"}
	}
	if m.wake != nil && m.claim.Locator == nil {
		if m.wake.park == nil {
			m.log.Info("supervise: a suspension reached a claim whose paced wake waits over no process; deciding it here",
				"reason", request.Reason, "by", request.By, "kind", m.wake.kind, "due", m.wake.due())
		}
		return m.suspendedFor(ctx, request, true, stopOwed)
	}
	if m.waitsOutLaunchFailures() && m.claim.Locator == nil {
		m.log.Info("supervise: a suspension reached a claim whose launch waits out the hour of its failed launches with no process; deciding it here",
			"reason", request.Reason, "by", request.By, "until", m.relaunch.until)
		return m.suspendedFor(ctx, request, true, stopOwed)
	}
	if m.wake != nil && request.Pause != 0 {
		m.log.Info("supervise: a project pause's stop reached a claim whose paced relaunch waits over the process it would replace; stopping that process now",
			"reason", request.Reason, "pause", request.Pause, "kind", m.wake.kind, "due", m.wake.due(), "incarnation", m.claim.Locator.Incarnation)
		return m.letProcessGoFor(ctx, request, true, stopOwed)
	}
	switch held := m.held; {
	case held != nil && request.By == SuspendedByReleased && held.By != SuspendedByReleased:
		m.log.Info("supervise: the held suspension keeps its own source over a released one", "reason", request.Reason,
			"pause", request.Pause, "held", held.Reason, "by", held.By)
	case held != nil && request.By == SuspendedByReleased && request.Pause == 0 && held.Pause != 0:
		m.log.Info("supervise: the held suspension of the project's pause keeps its pause over the idle release's", "reason", request.Reason,
			"pause", held.Pause)
	default:
		m.held, m.heldLaunch = &request, true
		m.log.Info("supervise: the suspension waits for the rule-resuming agent to become ready", "reason", request.Reason, "by", request.By)
	}
	return ErrSuspendHeld
}

// suspendedAgain is a suspension of an agent already suspended, and the one place a suspension's
// source changes under it (Claim.SuspendedBy). A source takes the agent over only when it
// outranks the one that holds it (suspensionRank, which says why each stands where it does): an
// operator's or the controller's suspend of an agent the daemon suspended, so the rule resumes it
// no more until a resume lifts it; an operator's suspend of an agent the controller suspended, so
// the controller's resume_agent lifts it no more; the project release's suspend of an agent whose
// idle pod was released, so the boot starts it rather than a wake; a daemon's, the controller's or
// an operator's suspend of an agent whose idle pod was released, so the linger, park, close,
// hand-over or hold that asked for it owns the agent and no later wake acts on it; and a daemon's,
// the controller's or an operator's suspend of an agent the project release stopped, so the boot
// does not start it. A take-over by the project release leaves the claim's update round in the
// same write (persistSuspension). The step-suspension mark follows this request by the rank rule
// (stepMark). The controller's suspend of an agent the operator holds is refused before it gets
// here (suspendRequest, Claim.HeldAgainst).
func suspendedAgain(m *Machine, ctx context.Context, ev Event) error {
	request, err := suspendRequest(m, ev)
	if err != nil {
		return err
	}
	changed := false
	if suspensionRank(request.By) > suspensionRank(m.claim.SuspendedBy) {
		m.log.Info("supervise: a suspension takes the suspended claim over", "reason", request.Reason,
			"by", request.By, "suspendedBy", m.claim.SuspendedBy)
		m.claim.SuspendedBy, changed = request.By, true
	}
	// The mark the claim carries follows this request by the rank rule (stepMark).
	if next := stepMark(m.claim.SuspendedBy, m.claim.StepSuspended, request); next != m.claim.StepSuspended {
		m.claim.StepSuspended, changed = next, true
	}
	if !changed {
		return nil
	}
	return m.persistSuspension(ctx)
}

// persistSuspension writes the suspended claim. A claim the project release stops leaves its
// update round in that same write (leaveRoundForRelease), and every other suspension leaves the
// round exactly as it is.
func (m *Machine) persistSuspension(ctx context.Context) error {
	if m.claim.ProjectReleased() && m.claim.UpdateRound != "" {
		return m.leaveRoundForRelease(ctx)
	}
	return m.persist(ctx)
}

// leaveRoundForRelease takes a claim the project release stopped out of its update round, in the
// write that stores it suspended, as a retirement does (retire): the release deletes the pod the
// round was opened over and replaces none, and the claim's next start, at the daemon's next boot,
// is in a new pod no round names. The ask an older daemon queued as a task and no turn confirmed
// goes with the round
// (dropsUpdateTask), in that same write; a task a turn confirmed stays, for the boot's start to
// send again. A suspended claim is asked nothing after the drop (answerAskFirstAfterDrop).
func (m *Machine) leaveRoundForRelease(ctx context.Context) error {
	drops := m.dropsUpdateTask()
	m.log.Info("supervise: the project release stops the claim and takes it out of its update round",
		"round", m.claim.UpdateRound, "dropsAsk", drops)
	return m.writeLeavingRound(ctx, drops)
}

// suspensionRank orders the sources a suspended claim can be held by, weakest first: a released
// claim's suspension is the weakest, because the release ended no phase and every wake may
// resume it; the daemon's is stronger, since it is a park, a linger, a close or a carry; the
// controller's is stronger again, since it holds against every rule (SuspendSource.Holds) and is
// project-wide work no rule lifts; the operator's is strongest and nothing takes it over. An
// exit's, and one recorded before sources existed, are the daemon's own and rank with its
// suspension, so that suspension leaves them where they are.
//
// The project release's stands between the idle release's and the daemon's. Above the idle
// release, so the project release takes over a claim an idle release is stopping and the next
// boot starts it rather than leaving it for a wake. Below the daemon, so a linger, park or close
// that lands during the project release takes over a claim it stopped: that claim's issue or
// tree has left the workflow, and the boot then leaves it to the close. The controller's and an
// operator's suspend take it over too, which is how the release holds the claims of a pod it
// leaves, and a suspension of either that holds is not taken over by the project release.
//
// A project pause's stop is a released suspension that names its pause (RequestSuspend.Pause),
// so it stands at the idle release's rank and takes no suspended claim over: the project
// release, a linger, park or close, the controller and the operator take over a claim a pause
// stopped as they take over one an idle release stopped. Which pause a held released suspension
// fires for is decided where it is held (holdSuspension, holdSuspendUntilReady), not by rank.
func suspensionRank(source SuspendSource) int {
	switch source {
	case SuspendedByReleased:
		return 1
	case SuspendedByProjectRelease:
		return 2
	case SuspendedByDaemon:
		return 3
	case SuspendedByController:
		return 4
	case SuspendedByOperator:
		return 5
	default:
		return 3
	}
}

// outranks is whether a suspension by r takes a suspension by held over: r holds — an operator's or
// the controller's — or is a step preparation's (StepSuspend), which does not hold but takes a
// weaker held one over, and r's source outranks held's (suspensionRank). It is the one statement of
// the rank rule, read where a held suspension changes under a request (holdSuspension) and where a
// request lands over one and keeps it unchanged (suspendRequest).
func (r RequestSuspend) outranks(held RequestSuspend) bool {
	return (r.By.Holds() || r.StepSuspend) && suspensionRank(r.By) > suspensionRank(held.By)
}

// stepMark is the step-suspension mark a claim or a held suspension carries after request lands over
// it, by source and mark now: a step preparation's suspension marks it, every other suspension of a
// rank at least the current one's clears it, and a weaker one that does not take the claim over
// leaves the mark where it stands (Claim.StepSuspended, RequestSuspend.StepSuspend). It is the one
// statement of the step mark's rule, read where the claim is suspended again (suspendedAgain) and
// where its held suspension changes (holdSuspension).
func stepMark(source SuspendSource, mark bool, request RequestSuspend) bool {
	if suspensionRank(request.By) >= suspensionRank(source) {
		return request.StepSuspend
	}
	return mark
}

// suspendAtTimeout is the held suspension's timer: the turn did not end by the hold's deadline, so
// the process is stopped mid-turn; or an earlier stop failed, and it is tried again. A project
// pause's hold whose pause has ended by then is dropped at the start of the decision, and this
// timer with it (dropEndedPauseHold, dropHeld), so the fence drops the timer and the turn runs on.
//
// A stop forced mid-turn is not the turn's end: the confirmed task did not finish, so it goes back
// interrupted, as a death in a turn takes it back. The task is taken back before the stop, as died
// does: a take-back that fails stops nothing and is tried again at the probe interval, and a crash
// between the two leaves a running claim holding an interrupted task, never a suspended claim holding
// a confirmed one, which settle would retire as a finished turn. What happens to it then is the
// suspension's: the operator's resume re-sends it to the same owner, and a daemon's suspension retires
// a phase's task with the phase (settle), so the next start hands the session its phase's resume task;
// the workspace, the issue's branch and the session are kept either way. The stop records the turn
// it cuts off, and the task it took back from that turn, as ended by the suspension (suspendNow,
// Machine.cutTurnOf, recordEnd).
func suspendAtTimeout(m *Machine, ctx context.Context, _ Event) error {
	if m.held == nil {
		return nil
	}
	if m.claim.State == StateWorking {
		m.log.Warn("supervise: the agent's turn has not ended; suspending it mid-turn", "by", m.held.By, "deadline", m.held.Deadline)
		if err := m.interrupted(ctx, "the held suspension's deadline ended the task's turn", ordinaryEnd); err != nil {
			m.arm(TimerSuspend, m.deps.Timeouts.Probe, "")
			return fmt.Errorf("take back the task of %s before its forced stop: %w", m.claim.Token, err)
		}
	} else {
		m.log.Info("supervise: trying the held suspension's stop again")
	}
	return m.suspendHeld(ctx)
}

// suspendRequest is the event a suspension's row is handed. The table routes only RequestSuspend
// there (kindOf's onSuspend); another event is a wiring error, and so is a suspension that names
// none of the operator, the controller, the daemon, the idle pod's release and the project release
// (a root's exit suspends it through RequestExit, never this), since the source is what decides
// whether the daemon may resume the claim and what becomes of the phase's task. So is a project
// pause's id on any source but the idle release's, or an id that is no pause's
// (RequestSuspend.Pause). Each is refused before anything is stopped, rather than a panic, a
// journal line with no reason, or a claim suspended by nobody. So is the controller's suspension
// of an agent the operator's suspension holds, held or landed (ErrOperatorHolds,
// Claim.HeldAgainst): it would change nothing of the claim, and the refusal says so where an
// answer of success would not.
//
// A project pause's stop whose pause is no longer the open one is answered ErrPauseEnded before
// anything reads the held suspension, in every row, so it stops nothing and takes no hold over: the
// resume ended the pause after the stop was asked (pauseStopEnded). The one such stop decided
// here is the one that already cut its claim's start short while its pause still stood (Handle,
// stopStart): that start leaves the claim launching with nothing running, which only this stop's
// own row completes (holdSuspendUntilReady), and the stop transaction then owes the role its
// launch, since its pause has ended (projectPause.stopTx in internal/daemon).
func suspendRequest(m *Machine, ev Event) (RequestSuspend, error) {
	request, ok := ev.(RequestSuspend)
	if !ok {
		return RequestSuspend{}, fmt.Errorf("suspend %s: the suspend action was handed %T, not a RequestSuspend", m.claim.Token, ev)
	}
	switch request.By {
	case SuspendedByOperator, SuspendedByController, SuspendedByDaemon, SuspendedByReleased, SuspendedByProjectRelease:
	default:
		return RequestSuspend{}, fmt.Errorf("suspend %s: the suspension names source %q, not operator, controller, daemon, released or project_release", m.claim.Token, request.By)
	}
	if request.Pause < 0 {
		return RequestSuspend{}, fmt.Errorf("suspend %s: the suspension names pause %d, which is no pause's id", m.claim.Token, request.Pause)
	}
	if request.Pause != 0 && request.By != SuspendedByReleased {
		return RequestSuspend{}, fmt.Errorf("suspend %s: the suspension names pause %d with source %q; a pause's stop names its pause's id with source %q",
			m.claim.Token, request.Pause, request.By, SuspendedByReleased)
	}
	if request.StepSuspend && request.By != SuspendedByDaemon {
		return RequestSuspend{}, fmt.Errorf("suspend %s: a step preparation's suspension names source %q, not the daemon", m.claim.Token, request.By)
	}
	if m.pauseStopEnded(request) && !m.startCutShort() {
		return RequestSuspend{}, fmt.Errorf("suspend %s for pause %d: %w", m.claim.Token, request.Pause, ErrPauseEnded)
	}
	if err := m.current().HeldAgainst(request.By); err != nil {
		return RequestSuspend{}, &RefusedError{State: m.claim.State, Request: "suspend", Err: err}
	}
	// A held suspension that outranks the request is returned unchanged (outranks): the hold keeps its
	// own source and reason, and a step preparation's keeps the claim suspended for its step's own
	// agent (Claim.StepSuspended) with no pause of the weaker request, so a pause's stop that meets it
	// records none of its own and ends as taken over once the hold lands (the daemon's pauseStop,
	// store.PauseStopTakenOver).
	if m.held != nil && m.held.outranks(request) {
		return *m.held, nil
	}
	return request, nil
}

// suspendNow stops the claim's process for request and keeps its session, recording what the
// stop ended as a suspension by request's source (endSuspended, letGo). It is the stop of the
// suspend row and of suspendHeld, not of every suspension of a live process: a held suspension
// that a replacement or a wake's turn ends stops through endHeld and letProcessGoFor, and a
// root's exit stops through exit. launch is whether the stop meets a launch its caller knows of
// (suspendedFor); the launch the claim itself owes is read here, before the stop lets its process
// go (stopOwesLaunch).
//
// The runtime's stop comes first, before the suspension's record, while View says the process is
// being stopped and the claim still shows the state it is leaving (makeStop). A stop the runtime
// refuses is the suspension's refusal: nothing is let go and nothing is written, so the claim, its
// row, its registration and the surviving process stand as they were, across a restart too. A stop
// that landed is followed by the record, and only once that write has landed or failed owed are the
// clean stop of the process's Envoy session sent, its capability revoked and its session's
// registration stopped (suspended, stopMade). A request whose sender read that the claim holds no
// session name it records sends no clean stop (RequestSuspend.owes). A record the store then
// refuses acts on none of those: the claim is built again over its row, which still records the
// process the runtime stopped, and the next observation finds that process gone and recovers it as
// a daemon start over the same row would (rebuild).
func (m *Machine) suspendNow(ctx context.Context, request RequestSuspend, launch bool) error {
	launch = launch || m.stopOwesLaunch()
	if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator)}); err != nil {
		return fmt.Errorf("suspend %s: %w", m.claim.Token, err)
	}
	return m.suspendedFor(ctx, request, launch, stopMade)
}

// stopOwesLaunch is whether a stop of the claim's process owes the role a launch, which a project
// pause's stop records for the resume (suspendedFor, PauseStop.LaunchOwed): a launch still waiting
// on the machine (launchMet), or the relaunch of the end the claim's record says is decided
// (Claim.DeathCharged), a death's or an end from outside the pod's. A restart forgets the wake
// that end parked, and the boot's stop of a paused project can reach the claim before the boot
// replays the end (RecordedDeath), so the record is what says the launch is owed.
func (m *Machine) stopOwesLaunch() bool {
	return m.launchMet() || m.claim.DeathCharged
}

// suspendedFor moves the claim to suspended for request, and says why. A suspension a project
// pause asked for (RequestSuspend.Pause) ends in the pause's stop transaction rather than the
// plain write (suspended, persistStop), carrying whether the role is owed a launch at the resume:
// launch is whether the stop met one its caller knows of — a start it cancelled, a launch held
// until ready, a wake's turn, a waiting relaunch — and a launch still waiting on the machine is
// read here too (launchMet); the task the claim holds is read where the stop is written
// (putStop). stops is suspended's, less the clean stop a request whose sender read that the claim
// holds no session name it records owes none of (RequestSuspend.owes).
func (m *Machine) suspendedFor(ctx context.Context, request RequestSuspend, launch bool, stops suspensionStops) error {
	var stop *PauseStop
	if request.Pause != 0 {
		stop = &PauseStop{Pause: request.Pause, LaunchOwed: launch || m.launchMet()}
	}
	// The suspension carries this request's mark: a step preparation's marks the claim and every
	// other suspension leaves it false, the rule Claim.StepSuspended owns. A held suspension lands
	// its own mark here through suspendHeld, which a step preparation set when it took the hold
	// (holdSuspension). It is set before the write below persists it.
	m.claim.StepSuspended = request.StepSuspend
	if err := m.suspended(ctx, request.By, stop, request.owes(stops)); err != nil {
		return err
	}
	m.log.Info("supervise: suspended", "reason", request.Reason, "by", request.By)
	return nil
}

// suspended moves the claim to suspended by by: its session kept, and the process it ends let go
// for the resume to wait out. The finished phase's unconfirmed task is retired after it by settle,
// which Handle runs after every row; a retirement that fails is reported, and the claim's next
// decision retires it before anything else. A project pause's stop is written through its stop
// transaction (persistStop); nil is a suspension of no pause, written as it always was.
//
// The suspension is written first, and only once that write has landed or failed owed does what
// it ends outside the machine follow (afterRecord): the process's capability revoked, its session's
// registration stopped, and, as stops says, the runtime's stop of the process the claim recorded
// (Runtime.Suspend of the locator read before letGo cleared it) and the clean stop of its Envoy
// session once that stop has returned (sessionGone). suspendNow made the runtime's stop before the
// record (runtimeStopMade), so at most the clean stop follows it (cleanStopOwed). Every other
// suspension that lets a process go — one over a process found gone or replaced, a root's exit —
// stops it after the record, best effort: a stop the runtime refuses then is logged at Error and
// recorded as a process possibly running (stopUnconfirmed), the suspension stands, and no clean
// stop follows it (stopRecorded). A suspension over a process a report found gone holds that clean
// stop for the record itself, ahead of the runtime's stop and whatever that stop answers (stopSent,
// suspendOverADeadProcess). A suspension the store refuses acts on none of it: the claim is built
// again over its row, and the decision answers the refusal. A claim that records no process — a
// start this suspension cancelled, a wake parked over none, a relaunch waiting — has nothing to
// stop, and revokes and stops what the let-go leaves.
//
// A launch its issue pod's gate holds leaves the gate as this suspension's at the end of the
// decision, so the start the gate grants next names a suspension as what ended its wait
// (endPodPark, podSuspension).
//
// A project pause's stop is made here: it names the pod it stops the role in (pauseStopPod), read
// before letGo clears the locator and the pod the launch waits on, and the machine's clock now.
func (m *Machine) suspended(ctx context.Context, by SuspendSource, stop *PauseStop, stops suspensionStops) error {
	loc, session, file := cloneLocator(m.claim.Locator), m.claim.Session, m.claim.SessionFile
	if stop != nil {
		stop.PodUID, stop.At = m.pauseStopPod(loc), m.deps.Clock.Now()
	}
	after := m.letGo(ctx, endSuspended(by))
	if loc != nil {
		s := processStop{loc: loc, made: stops&runtimeStopMade != 0}
		if stops&cleanStopOwed != 0 {
			s.session, s.sessionFile = session, file
		}
		after.stops = []processStop{s}
	}
	m.claim.State, m.claim.SuspendedBy = StateSuspended, by
	m.awaitRecord(after)
	if stop != nil {
		return m.persistStop(ctx, *stop)
	}
	return m.persistSuspension(ctx)
}

// pauseStopPod is the pod in which a project pause's stop stops the claim's role
// (PauseStop.PodUID), read before the stop lets the process go (letGo clears what it reads): the
// pod of loc, the claim's process; else the pod the claim's launch waits on (awaitsPod); else the
// pod the runtime reads the claim's issue holds now (runtime.IssuePodReader), the one the role
// would have run in. It is "" where none can be named: a runtime whose processes run in no pod,
// and an issue whose Sandbox holds no pod or that the runtime cannot read. A stop that names no
// pod covers whatever pod the issue has (pods.PauseStopPods).
func (m *Machine) pauseStopPod(loc *runtime.Locator) string {
	if pod := locatorPod(loc); pod != "" {
		return pod
	}
	if awaited := m.awaitsPod; awaited != nil {
		if pod := locatorPod(&awaited.pod); pod != "" {
			return pod
		}
	}
	if reader, ok := m.deps.Runtime.(runtime.IssuePodReader); ok {
		if pod, read := reader.IssuePod(m.claim.Issue); read {
			return pod
		}
	}
	return ""
}

// suspendHeld runs the held suspension's stop. One the runtime refuses stays held and is tried
// again at the probe interval, as the registration deadline retries its own: the operator's
// suspend, answered 202, has nothing else to retry it. A stop that landed has let the process go
// and the hold with it (letGo), whether or not its write then failed; nothing is retried then, and
// m.held is nil — which is how a caller tells the two apart. A write the store refused ends with
// the claim built again over its row, the hold dropped with the rest of memory, as a restart drops
// it, for whoever holds the request to ask again.
func (m *Machine) suspendHeld(ctx context.Context) error {
	request := m.held
	if request == nil {
		return fmt.Errorf("supervise: no suspension of %s is held", m.claim.Token)
	}
	if err := m.suspendNow(ctx, *request, m.heldLaunch); err != nil {
		if m.held != nil {
			m.arm(TimerSuspend, m.deps.Timeouts.Probe, "")
		}
		return err
	}
	return nil
}

// suspendHeldAtEnd is suspendHeld at the end of the turn, or of the compaction, the claim is
// still stored working for (turnEnded, compactEnded): nothing runs any more, so the stop cuts
// off no turn, and the let-go it makes reads the claim in back, the state that end gives the
// claim back in, for its record (Machine.heldStopBack, endState, recordEnd). Read as the working it
// is still stored in, the record would tell the next process that the turn it was in was
// interrupted, of a turn that had ended or a compaction that ran none. The claim's own state is
// left alone, as is everything else the stop decides: the end sets it once the hold's outcome is
// known, and the mark goes when the stop returns, landed or refused.
func (m *Machine) suspendHeldAtEnd(ctx context.Context, back ClaimState) error {
	m.heldStopBack = back
	defer func() { m.heldStopBack = "" }()
	return m.suspendHeld(ctx)
}

// dropHeld ends the held suspension without running it.
func (m *Machine) dropHeld() {
	m.held, m.heldLaunch = nil, false
	m.disarm(TimerSuspend)
}

// endHeld is the claim's process found dead, or alive holding an address a process launched now is
// not handed (repoint), while a suspension is held. Nothing is left to hold the suspension for, so
// the claim is suspended rather than relaunched, and nothing is charged: died asks before it charges
// anything. The stop and the suspension are the two steps every claim with nothing left to run
// takes, written once (letProcessGoFor). stops says whether the decision that reached here has
// already sent the clean stop of the process's Envoy session (sessionGone): a death a probe
// judged has (died, stopSent), and a replacement (replaceNow) and a paced launch's turn (wakeNow)
// have not (stopOwed). replaceNow is reached by displaced too — a process found gone, or another
// runtime's process — and stopOwed is right there as well: a displaced process may still run
// under another runtime, so its clean stop waits for the runtime's stop, and a stop the runtime
// refused sends nothing. launch is whether the caller ends the hold in a launch's place — a wake's
// turn (wakeNow) — which a project pause's stop owes the role (suspendedFor).
//
// What the stop ends is recorded as a suspension by the held request's source (endSuspended):
// the suspension is what ends the process, rather than the relaunch it replaces. A death or a
// displacement that reached here recorded its own end first (died, displaced), and that record
// stands.
func (m *Machine) endHeld(ctx context.Context, launch bool, stops suspensionStops) error {
	request, launched := *m.held, m.heldLaunch
	m.dropHeld()
	return m.letProcessGoFor(ctx, request, launch || launched, stops)
}

// suspensionStops is what a suspension that lets its claim's process go owes that process once
// the suspension's record is written (suspended), as two flags: runtimeStopMade, the runtime's
// stop made before the record, so no runtime stop follows it, and cleanStopOwed, the clean stop of
// the process's Envoy session (sessionGone) owed after the record. Without runtimeStopMade the
// runtime's stop follows the record, best effort (stopRecorded); without cleanStopOwed no clean
// stop follows it, whether the decision sends that stop itself or its request owes none
// (RequestSuspend.owes).
type suspensionStops uint8

const (
	// runtimeStopMade says the decision made the runtime's stop before the record, and a stop the
	// runtime refused ended the decision there (suspendNow), so no runtime stop follows the record
	// (processStop.made).
	runtimeStopMade suspensionStops = 1 << iota
	// cleanStopOwed says the clean stop of the process's Envoy session is owed after the record:
	// once the runtime's stop has returned, or at once where runtimeStopMade is set
	// (processStop.session). owes clears it for a request that owes no clean stop.
	cleanStopOwed
)

// The stops a decision tells suspended, by what it did before the record. owes may clear
// cleanStopOwed from any of them before suspended reads them (RequestSuspend.owes).
const (
	// stopOwed is cleanStopOwed alone: the decision has stopped nothing and sent nothing, so the
	// runtime's stop, best effort, and then the clean stop follow the record (letProcessGoFor over a
	// replaced process, a root's exit). owes answers stopSent for it where the request owes no
	// clean stop.
	stopOwed = cleanStopOwed
	// stopSent is neither flag: the runtime's stop alone follows the record, and no clean stop. A
	// decision tells it where it handles the clean stop itself, for a process a death or a report
	// found gone: died sends it before its take-back (sessionGone), and suspendOverADeadProcess joins
	// it to the acts that wait for the record, ahead of this stop, where its request owes one. owes
	// answers it too for stopOwed where the request owes no clean stop, which then nothing sends.
	stopSent suspensionStops = 0
	// stopMade is both flags: the decision made the runtime's stop before the record (suspendNow),
	// so only the clean stop follows it. owes answers runtimeStopMade alone for it where the
	// request owes no clean stop, and then no stop of the process follows the record.
	stopMade = runtimeStopMade | cleanStopOwed
)

// owes is what a suspension for r owes the process it lets go once its record is written: stops,
// less cleanStopOwed where r's sender read that the claim holds no session name it records
// (RequestSuspend.sessionNotHeld), and stops unchanged for any other request. That clean stop's
// hold check (sessionGone) would refuse it, and it asks the store on Machine.write's own bounds,
// which neither the sender's bound nor a stop of the daemon ends, so the request owes it not and
// asks nothing: stopOwed becomes stopSent, the runtime's stop alone, whose clean stop nothing
// sends; stopMade becomes runtimeStopMade alone, which leaves no stop of the process to follow the
// record; and stopSent stays as it is.
func (r RequestSuspend) owes(stops suspensionStops) suspensionStops {
	if r.sessionNotHeld {
		return stops &^ cleanStopOwed
	}
	return stops
}

// suspendOverADeadProcess runs the suspension of a claim stored working that no process stands
// behind: the daemon's last report of the process it records found it gone, and the relaunch that
// would have replaced it never ran (holdSuspension, which states when this path is taken). It is
// what a death with a suspension already held does (died, endHeld), for a suspension that
// arrives after the death rather than before it.
//
// The task of the dead turn goes back to waiting first, unconfirmed and under its id, exactly
// as a death in a turn takes it back (interrupted): the turn ran, the agent read the task, and
// no process finished it. It carries the note of a pod that ran out of memory where the report
// that found the process gone said so (goneDeath's OutOfMemory), and the claim keeps that report's
// cause of the death for the operator's listing and a failed claim's notices (goneDeath,
// deathCause, Claim.LastDeathCause), as died keeps the death it judges. A take-back the store will
// not write stops everything — nothing is stopped, nothing is sent and the task is left as it
// stands — so the caller's next request takes it back then, rather than this leaving a suspended
// claim holding a task settle would retire as a finished turn. What becomes of the death's cause
// turns on the rule: a take-back whose write the rule owes keeps it, a true account of the death,
// and owes the claim write that records it, as died keeps the cause its own failed take-back
// leaves; a take-back the rule refuses puts the last death's cause back, so memory holds what the
// row holds.
//
// The clean stop of the dead process's Envoy session (sessionGone) waits for the suspension's
// record, as every act outside the machine of a decision that ends its claim's process does: it
// joins the acts that wait for that write (awaitRecord) as a stop already made (processStop.made),
// ahead of the runtime's stop of the process, and goes once the write has landed or failed owed,
// whatever the runtime's stop of a process already dead then answers, since that process has ended
// either way. letProcessGoFor is told this decision sends it (stopSent), so the one end is one
// stop. A suspension the store refuses sends none: the claim is built again over its row, which
// still records the process live (settleRefusal), and the next decision over that process — the
// death the sweep judges (died), or the suspension asked again once a read finds the process gone —
// sends it then. Sent before the write, it would leave the session stopped for a claim the store
// holds standing. The report that found the process gone may be no death died judged: where the
// recovery's own read is the first to find it (ReadProcess) — after a restart, or before any sweep
// has reported it — this is the one stop that death gets, and without it the listener would keep
// the dead session's role and issue claims while the fresh session forgets that session's id. Where
// died did judge the death, the stop goes again for a registration already ended, which tells the
// listener nothing new. A request whose sender read that the claim holds no name it records sends
// none, and asks the store nothing for one (RequestSuspend.sessionNotHeld).
//
// What the dead process ended is recorded as its death once the take-back has landed (recordEnd,
// endDied, of the same goneDeath): the take-back's own mark is what tells the record that the
// task was taken from the dead turn (Machine.cutTurnOf), and the stop's let-go that follows finds
// this launch's record standing and records no suspension in its place. So the task is sent again
// saying the process died, which is what the sentence in front of it reads from that record
// (interruptedTask, relaunchSentence), rather than saying a suspension ended it. Where died judged
// the death, its record stands and this adds none. A take-back that fails records nothing, as it
// changes nothing else.
//
// Nothing is charged, as endHeld charges nothing. Where died judged the death it was charged
// there, or found to have nothing to charge (Claim.DeathCharged). Where the read is the first to
// find it no judgement ran, and that death is charged nothing at all: the suspension is an
// operator's or the controller's explicit act of recovery, and charging it would walk the claim
// toward the deaths limit for a death the daemon is being asked to recover from. A suspension is
// no launch failure of its own either.
func (m *Machine) suspendOverADeadProcess(ctx context.Context, request RequestSuspend) error {
	cause, at := m.claim.LastDeathCause, m.claim.LastDeathAt
	m.claim.LastDeathCause, m.claim.LastDeathAt = deathCause(m.goneDeath), m.deps.Clock.Now()
	if method, err := m.takeBackInterrupted(ctx, "the process the task's turn ran on is gone", m.goneDeath.OutOfMemory); err != nil {
		if writeFailureOf(err) == WriteOwed {
			m.oweWrite(method, err)
		} else {
			m.claim.LastDeathCause, m.claim.LastDeathAt = cause, at
		}
		return err
	}
	m.recordEnd(ctx, endDied(m.goneDeath), m.goneDeath.Cause.Kind, false, false, false)
	if !request.sessionNotHeld {
		m.awaitRecord(afterRecord{stops: []processStop{{loc: cloneLocator(m.claim.Locator), made: true,
			session: m.claim.Session, sessionFile: m.claim.SessionFile}}})
	}
	return m.letProcessGoFor(ctx, request, false, stopSent)
}

// letProcessGoFor suspends the claim for request and, once that suspension is written, asks the
// runtime to stop the claim's process (suspended). It is written once because three paths take
// exactly these steps: a process found dead, at a stale address or otherwise replaced while a
// suspension is held (endHeld), a project pause's stop of a relaunch parked over the process it
// would replace (holdSuspendUntilReady), and a suspension that arrives over a process the daemon
// has already found gone (suspendOverADeadProcess). Its stop is best effort, so it follows the
// record: a suspension the store refuses stops nothing, and a runtime that cannot stop the process
// once the suspension is written is logged and recorded (stopUnconfirmed), the claim suspended all
// the same, as a failed claim is (fail): the claim runs nothing either way, and a process the
// runtime would not stop goes on holding what it runs on, which is the owner of a stalled worker's
// to hear (the daemon's stallBackstopRecord).
//
// Once the runtime's stop has returned it sends the clean stop of the process's Envoy session,
// unless stops says this decision sends it itself (stopSent, suspended), or request's sender read
// that the claim holds no name it records (RequestSuspend.owes). launch is a launch the caller
// knows the stop meets, beside the launch the claim itself owes, read before the let-go clears
// what it reads (stopOwesLaunch).
func (m *Machine) letProcessGoFor(ctx context.Context, request RequestSuspend, launch bool, stops suspensionStops) error {
	return m.suspendedFor(ctx, request, launch || m.stopOwesLaunch(), stops)
}
