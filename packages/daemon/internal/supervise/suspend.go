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

func suspend(m *Machine, ctx context.Context, ev Event) error {
	request, err := suspendRequest(m, ev)
	if err != nil {
		return err
	}
	return m.suspendNow(ctx, request, false)
}

func holdSuspension(m *Machine, ctx context.Context, ev Event) error {
	request, err := suspendRequest(m, ev)
	if err != nil {
		return err
	}
	if m.claim.Locator != nil && m.processGone && !m.launchWaits() && m.compacting == nil {
		m.log.Info("supervise: a suspension reached a claim stored working over a process the daemon found gone; deciding it here",
			"reason", request.Reason, "by", request.By, "incarnation", m.claim.Locator.Incarnation)
		return m.suspendOverADeadProcess(ctx, request)
	}
	if ev.(RequestSuspend).NeverHold {
		return &RefusedError{State: m.claim.State, Request: "suspend",
			Reason: "the claim's agent is in a turn, and this suspension is not one that is held for the turn's end"}
	}
	deadline := ev.(RequestSuspend).Deadline
	if ev.(RequestSuspend).By.Holds() {
		deadline = m.deps.Clock.Now().Add(m.deps.Timeouts.Stop)
	}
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
	m.held.StepSuspend = stepMark(m.held.By, m.held.StepSuspend, request)
	if !deadline.IsZero() && (m.held.Deadline.IsZero() || deadline.Before(m.held.Deadline)) {
		m.held.Deadline = deadline
		if a, ok := m.timers[TimerSuspend]; !ok || deadline.Before(a.due) {
			m.armAt(TimerSuspend, deadline, "")
			m.log.Info("supervise: the held suspension stops the agent at its deadline if its turn has not ended", "deadline", deadline, "by", m.held.By)
		}
	}
	return ErrSuspendHeld
}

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
	if next := stepMark(m.claim.SuspendedBy, m.claim.StepSuspended, request); next != m.claim.StepSuspended {
		m.claim.StepSuspended, changed = next, true
	}
	if !changed {
		return nil
	}
	return m.persistSuspension(ctx)
}

func (m *Machine) persistSuspension(ctx context.Context) error {
	if m.claim.ProjectReleased() && m.claim.UpdateRound != "" {
		return m.leaveRoundForRelease(ctx)
	}
	return m.persist(ctx)
}

func (m *Machine) leaveRoundForRelease(ctx context.Context) error {
	drops := m.dropsUpdateTask()
	m.log.Info("supervise: the project release stops the claim and takes it out of its update round",
		"round", m.claim.UpdateRound, "dropsAsk", drops)
	return m.writeLeavingRound(ctx, drops)
}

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

func (r RequestSuspend) outranks(held RequestSuspend) bool {
	return (r.By.Holds() || r.StepSuspend) && suspensionRank(r.By) > suspensionRank(held.By)
}

func stepMark(source SuspendSource, mark bool, request RequestSuspend) bool {
	if suspensionRank(request.By) >= suspensionRank(source) {
		return request.StepSuspend
	}
	return mark
}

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
	if m.held != nil && m.held.outranks(request) {
		return *m.held, nil
	}
	return request, nil
}

func (m *Machine) suspendNow(ctx context.Context, request RequestSuspend, launch bool) error {
	launch = launch || m.stopOwesLaunch()
	if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator)}); err != nil {
		return fmt.Errorf("suspend %s: %w", m.claim.Token, err)
	}
	return m.suspendedFor(ctx, request, launch, stopMade)
}

func (m *Machine) stopOwesLaunch() bool {
	return m.launchMet() || m.claim.DeathCharged
}

func (m *Machine) suspendedFor(ctx context.Context, request RequestSuspend, launch bool, stops suspensionStops) error {
	var stop *PauseStop
	if request.Pause != 0 {
		stop = &PauseStop{Pause: request.Pause, LaunchOwed: launch || m.launchMet()}
	}
	m.claim.StepSuspended = request.StepSuspend
	if err := m.suspended(ctx, request.By, stop, request.owes(stops)); err != nil {
		return err
	}
	m.log.Info("supervise: suspended", "reason", request.Reason, "by", request.By)
	return nil
}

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

func (m *Machine) suspendHeldAtEnd(ctx context.Context, back ClaimState) error {
	m.heldStopBack = back
	defer func() { m.heldStopBack = "" }()
	return m.suspendHeld(ctx)
}

func (m *Machine) dropHeld() {
	m.held, m.heldLaunch = nil, false
	m.disarm(TimerSuspend)
}

func (m *Machine) endHeld(ctx context.Context, launch bool, stops suspensionStops) error {
	request, launched := *m.held, m.heldLaunch
	m.dropHeld()
	return m.letProcessGoFor(ctx, request, launch || launched, stops)
}

type suspensionStops uint8

const (
	runtimeStopMade suspensionStops = 1 << iota
	cleanStopOwed
)

const (
	stopOwed                 = cleanStopOwed
	stopSent suspensionStops = 0
	stopMade                 = runtimeStopMade | cleanStopOwed
)

func (r RequestSuspend) owes(stops suspensionStops) suspensionStops {
	if r.sessionNotHeld {
		return stops &^ cleanStopOwed
	}
	return stops
}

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

func (m *Machine) letProcessGoFor(ctx context.Context, request RequestSuspend, launch bool, stops suspensionStops) error {
	return m.suspendedFor(ctx, request, launch || m.stopOwesLaunch(), stops)
}
