package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

var ErrInTurn = wait.New("the claim's agent is in a turn, and the daemon's end cuts off no turn")

var ErrPauseEnded = errors.New("the pause this end names has ended, so nothing was ended")

var ErrNotThatIncarnation = errors.New("the claim does not run the incarnation this end names, so nothing was ended")

func endSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	reason := request.Reason
	cutShort := m.startCutShort()
	if m.pauseEnded(request) && !cutShort {
		m.log.Info("supervise: the pause this end names has ended; nothing is ended", "pause", request.Pause, "reason", reason)
		return fmt.Errorf("end %s for pause %d: %w", m.claim.Token, request.Pause, ErrPauseEnded)
	}
	if request.Incarnation != "" && (m.claim.Locator == nil || m.claim.Locator.Incarnation != request.Incarnation) {
		m.log.Info("supervise: the end names an incarnation the claim does not run; nothing is ended",
			"incarnation", request.Incarnation, "runs", m.claim.Locator != nil, "reason", reason)
		return fmt.Errorf("end %s at incarnation %s: %w", m.claim.Token, request.Incarnation, ErrNotThatIncarnation)
	}
	kind, cut := daemonEnd, "the daemon ended the session in its turn: "+reason
	switch {
	case request.ProjectRelease:
		kind, cut = releaseEnd, "the daemon ended the session in its turn: the project release's bound passed"
	case request.Suspend:
		kind = suspendEnd
	}
	release := request.Release && !request.ProjectRelease
	if m.claim.State == StateWorking {
		if !m.deadTurn() && request.CutsTurn {
			m.log.Info("supervise: the end cuts the claim's turn off", "reason", reason, "projectRelease", request.ProjectRelease)
			if m.compacting == nil {
				if err := m.interrupted(ctx, cut, ordinaryEnd); err != nil {
					return fmt.Errorf("take back the task of %s before its end: %w", m.claim.Token, err)
				}
			}
			return m.endNow(ctx, kind, release)
		}
		if !m.deadTurn() {
			m.log.Info("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing", "reason", reason)
			return ErrInTurn
		}
		m.log.Info("supervise: the daemon's end reached a claim stored working over a process the daemon found gone; ending it here",
			"reason", reason, "incarnation", m.claim.Locator.Incarnation)
		if err := m.oweLaunchOfPauseEnd(ctx, request, cutShort); err != nil {
			return err
		}
		if kind == releaseEnd {
			return m.endOverADeadProcess(ctx, releaseEnd)
		}
		return m.endOverADeadProcess(ctx, deadEnd)
	}
	if m.stoppedAStart() {
		m.log.Info("supervise: the end stopped the claim's start", "reason", reason)
	}
	m.log.Info("supervise: ending the claim's session", "reason", reason, "state", m.claim.State,
		"process", m.claim.Locator != nil, "projectRelease", request.ProjectRelease)
	if err := m.oweLaunchOfPauseEnd(ctx, request, cutShort); err != nil {
		return m.cutShortEndFailed(request, cutShort, err)
	}
	if err := m.endNow(ctx, kind, release); err != nil {
		return m.cutShortEndFailed(request, cutShort, err)
	}
	return nil
}

func (m *Machine) cutShortEndFailed(request RequestEnd, cutShort bool, err error) error {
	if !cutShort {
		return err
	}
	if m.launchRecordsNoProcess() {
		m.startMu.Lock()
		m.startStopped = true
		m.startMu.Unlock()
	}
	m.cutShortEnd = &request
	m.arm(TimerPause, m.deps.Timeouts.Probe, "")
	m.log.Warn("supervise: the end of the start it cut short failed; the claim's next decision, at the probe interval at the latest, ends it again",
		"pause", request.Pause, "state", m.claim.State, "retry", m.deps.Timeouts.Probe, "error", err)
	return err
}

func (m *Machine) endCutShortAgain(ctx context.Context) error {
	request := m.cutShortEnd
	m.cutShortEnd = nil
	if request == nil || !m.startCutShort() {
		return nil
	}
	m.log.Info("supervise: ending again the start an end cut short", "pause", request.Pause, "reason", request.Reason)
	return endSession(m, ctx, *request)
}

func (m *Machine) oweLaunchOfPauseEnd(ctx context.Context, request RequestEnd, cutShort bool) error {
	if request.Pause == 0 || !m.pauseEndOwesLaunch() || cutShort && m.pauseEnded(request) {
		return nil
	}
	err := m.owePauseLaunch(ctx, request.Pause)
	if cutShort && errors.Is(err, ErrPauseEnded) {
		m.log.Info("supervise: the pause ended while its end cut the claim's start short; the start is ended, and the pause owes it nothing",
			"pause", request.Pause)
		return nil
	}
	if err != nil {
		return fmt.Errorf("end %s for pause %d: %w", m.claim.Token, request.Pause, err)
	}
	return nil
}

func (m *Machine) pauseEndOwesLaunch() bool {
	p := m.claim.Pending
	return m.launchMet() || slices.Contains(booting, m.claim.State) || m.claim.DeathCharged ||
		m.deadTurn() && p != nil || p != nil && p.ConfirmedAt.IsZero()
}

func (m *Machine) pauseEnded(request RequestEnd) bool {
	if request.Pause == 0 {
		return false
	}
	if m.deps.Paused == nil {
		return true
	}
	open, paused := m.deps.Paused()
	return !paused || open != request.Pause
}

func (m *Machine) deadTurn() bool {
	return m.claim.State == StateWorking && m.claim.Locator != nil && m.processGone && !m.launchWaits() && m.compacting == nil
}

func (m *Machine) startCutShort() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startStopped && m.launchRecordsNoProcess()
}

func (m *Machine) endNow(ctx context.Context, kind endKind, release bool) error {
	if m.claim.Locator == nil {
		return m.ended(ctx, kind, stopOwed)
	}
	if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator), release: release}); err != nil {
		return fmt.Errorf("end %s: %w", m.claim.Token, err)
	}
	return m.ended(ctx, kind, stopMade)
}

func (m *Machine) ended(ctx context.Context, kind endKind, stops endStops) error {
	cause := kind.cause()
	loc, session, file := cloneLocator(m.claim.Locator), m.claim.Session, m.claim.SessionFile
	after := m.letGo(ctx, cause)
	if loc != nil || stops == releaseAfter {
		s := processStop{loc: loc, made: stops == stopMade, release: stops == releaseAfter}
		if stops != stopSent {
			s.session, s.sessionFile = session, file
		}
		after.stops = []processStop{s}
	}
	if !m.launchMet() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	if m.claim.State != StateQueued {
		m.claim.MessageMarkAt = time.Time{}
	}
	m.claim.State = StateQueued
	m.claim.EndKeptTask = m.endKeepsTask(kind) || m.claim.Held != ""
	m.claim.ProjectReleaseStopped = kind == releaseEnd
	if p := m.claim.Pending; p != nil && p.Phase != "" && !m.claim.EndKeptTask {
		m.endRetires = p.ID
	}
	m.awaitRecord(after)
	write := m.persist
	if kind == releaseEnd && m.claim.UpdateRound != "" {
		write = m.leaveRoundForRelease
	}
	if err := write(ctx); err != nil {
		return err
	}
	m.log.Info("supervise: the claim's session ended; the claim is queued with its session kept", "cause", cause,
		"projectRelease", kind == releaseEnd)
	return nil
}

func (m *Machine) leaveRoundForRelease(ctx context.Context) error {
	drops := m.dropsUpdateTask()
	m.log.Info("supervise: the project release ends the claim's session and takes it out of its update round",
		"round", m.claim.UpdateRound, "dropsAsk", drops)
	m.clearUpdate()
	if drops {
		return m.retirePending(ctx)
	}
	return m.persist(ctx)
}

type endKind int

const (
	daemonEnd endKind = iota
	deadEnd
	releaseEnd
	suspendEnd
	stopEnd
	closeEnd
	exitEnd
)

func (k endKind) cause() string {
	switch k {
	case stopEnd:
		return endStopped
	case closeEnd, exitEnd:
		return noEnd
	}
	return endEnded
}

func (m *Machine) endKeepsTask(kind endKind) bool {
	switch kind {
	case closeEnd, deadEnd, releaseEnd, suspendEnd:
		return true
	case stopEnd, exitEnd:
		return !m.claim.treeRoot()
	}
	return false
}

type endStops int

const (
	stopOwed endStops = iota
	stopSent
	stopMade
	releaseAfter
)

func (m *Machine) endOverADeadProcess(ctx context.Context, kind endKind) error {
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
	m.awaitRecord(afterRecord{stops: []processStop{{loc: cloneLocator(m.claim.Locator), made: true,
		session: m.claim.Session, sessionFile: m.claim.SessionFile}}})
	return m.ended(ctx, kind, stopSent)
}

func freshSessionOf(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestFreshSession)
	if err := askedBy(m, "fresh session", request.By); err != nil {
		return err
	}
	why, err := forgottenBy(request.By)
	if err != nil {
		return &RefusedError{State: m.claim.State, Request: "fresh session", Err: err}
	}
	if err := m.mayForget(ctx, "fresh session"); err != nil {
		return err
	}
	if m.claim.State == StateWorking && !m.deadTurn() {
		return &RefusedError{State: m.claim.State, Request: "fresh session",
			Reason: "the agent is in a turn, which a fresh session does not cut off; ask again once the turn has ended"}
	}
	m.log.Info("supervise: a fresh session of the agent: its session is left behind and a new agent launched",
		"by", string(request.By), "session", m.claim.Session, "state", string(m.claim.State))
	switch {
	case m.claim.State == StateWorking:
		if err := m.endOverADeadProcess(ctx, deadEnd); err != nil {
			return err
		}
	case m.claim.State != StateQueued:
		m.keepWakePlace()
		if err := m.endNow(ctx, daemonEnd, false); err != nil {
			return err
		}
	}
	return m.revive(ctx, "fresh session", exemptWake(ev) && m.keptPlace.IsZero(), true, nil, StartWork{}, why, true, nil)
}
