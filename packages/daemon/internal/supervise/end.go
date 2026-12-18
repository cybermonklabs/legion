package supervise

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ErrInTurn answers the daemon's end of a claim whose agent is in a turn, or whose session is
// being compacted (RequestEnd, endSession): the end changes nothing, holds nothing and arms
// nothing, since no turn is cut off by the daemon's own end. It is a wait, not a refusal: a caller
// that keeps the request durably asks again on its own backoff, and the claim answers nil once
// its session is ended.
var ErrInTurn = wait.New("the claim's agent is in a turn, and the daemon's end cuts off no turn")

// ErrPauseEnded answers a project pause's end of a claim's session (RequestEnd.Pause) that reaches
// its claim once that pause is no longer the open one (Deps.Paused): the resume ended it between
// the stop's ask and the machine's decision, or a later pause followed it, which asks its own.
// Nothing was ended. It is not a refusal: the stop's asker is answered that its pause no longer
// asks anything (pauseEnded).
var ErrPauseEnded = errors.New("the pause this end names has ended, so nothing was ended")

// endSession is the daemon's own end of a claim's session (RequestEnd): the process, or the
// launch under way, is let go, the recorded session kept, and the claim left queued, which the
// desired state's next start launches again (spawn). Nothing records who ended it or why beyond
// the line it logs.
//
// A claim in a turn, or in a compaction, is not ended: the request answers ErrInTurn and changes
// nothing — unless the end cuts turns (RequestEnd.CutsTurn, a backlog's end): the turn's task is
// taken back interrupted, as a death in a turn takes it back, and the process stopped now, so the
// next launch is told the turn it was in was cut off. The one claim stored working that every end
// ends is the one no process stands behind,
// whose last report of the process it records found it gone and whose relaunch never ran
// (processGone, Claim.ProcessGone, which states the two windows that leave one): the turn the
// dead process was running ended with it, and there is nothing left to cut off
// (endOverADeadProcess). A launch waiting its paced turn owns the process it waits over
// (launchWaits), and a compaction in flight is a claim whose session Oh My Pi is writing a summary
// of, which the compaction's own end gives back (compactEnded): neither is this row's to end.
//
// A launch under way — launching, shim_connected or registered — is stopped at once: its agent
// has not come ready, so it has run no turn, and a backlog's stop of it must land now so the
// issue's slot returns (record.SlotRule.KeepsSlot). A claim whose launch made no process — a
// start this end cancelled before it took the lock (Handle, stoppedAStart), a wake the pacing
// parked, a launch waiting at its issue pod's gate or out the hour of its failed launches — has
// nothing to stop, and its let-go takes that launch with it (letGo).
//
// An end a project pause asked for (RequestEnd.Pause) whose pause is no longer the open one ends
// nothing and answers ErrPauseEnded, decided here under the lock, so a stop the resume overtook
// ends no session after the resume (pauseEnded). The one such end decided all the same is one
// that already cut its claim's start short while its pause still stood (Handle, startCutShort):
// that start left the claim launching with nothing running, which only this end completes.
func endSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	reason := request.Reason
	if m.pauseEnded(request) && !m.startCutShort() {
		m.log.Info("supervise: the pause this end names has ended; nothing is ended", "pause", request.Pause, "reason", reason)
		return fmt.Errorf("end %s for pause %d: %w", m.claim.Token, request.Pause, ErrPauseEnded)
	}
	if m.claim.State == StateWorking {
		if !m.deadTurn() && request.CutsTurn {
			m.log.Info("supervise: the end cuts the claim's turn off: a move to backlog freezes its issue's writers", "reason", reason)
			if m.compacting == nil {
				if err := m.interrupted(ctx, "the daemon ended the session in its turn: the issue moved to backlog", ordinaryEnd); err != nil {
					return fmt.Errorf("take back the task of %s before its end: %w", m.claim.Token, err)
				}
			}
			return m.endNow(ctx)
		}
		if !m.deadTurn() {
			m.log.Info("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing", "reason", reason)
			return ErrInTurn
		}
		m.log.Info("supervise: the daemon's end reached a claim stored working over a process the daemon found gone; ending it here",
			"reason", reason, "incarnation", m.claim.Locator.Incarnation)
		return m.endOverADeadProcess(ctx)
	}
	if m.stoppedAStart() {
		m.log.Info("supervise: the end stopped the claim's start", "reason", reason)
	}
	m.log.Info("supervise: ending the claim's session", "reason", reason, "state", m.claim.State,
		"process", m.claim.Locator != nil)
	return m.endNow(ctx)
}

// pauseEnded is whether request is a project pause's end (RequestEnd.Pause) whose pause is not the
// open one now (Deps.Paused): such an end ends nothing (endSession), and Handle cuts no start
// short for it.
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

// deadTurn is whether the claim is stored working over a process the daemon's last report of it
// found gone, with no launch waiting to replace it and no compaction in flight (processGone,
// Claim.ProcessGone): no turn runs, so an end or a fresh session over it cuts nothing off.
func (m *Machine) deadTurn() bool {
	return m.claim.State == StateWorking && m.claim.Locator != nil && m.processGone && !m.launchWaits() && m.compacting == nil
}

// startCutShort is whether the end being decided cut its claim's start short (Handle, stopStart)
// and left it launching with nothing running, read without taking it, since that end's own row
// takes it (endSession, stoppedAStart).
func (m *Machine) startCutShort() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startStopped && m.launchRecordsNoProcess()
}

// endNow stops the claim's process and keeps its session, and leaves the claim queued (ended). The
// runtime's stop comes first, before the end's record, while View says the process is being
// stopped and the claim still shows the state it is leaving (makeStop). A stop the runtime refuses
// is the end's refusal: nothing is let go and nothing is written, so the claim, its row, its
// registration and the surviving process stand as they were, across a restart too. A stop that
// landed is followed by the record, and only once that write has landed or failed owed are the
// clean stop of the process's Envoy session sent, its capability revoked and its session's
// registration stopped (ended, stopMade). A record the store then refuses acts on none of those:
// the claim is built again over its row, which still records the process the runtime stopped,
// and the next observation finds that process gone and recovers it as a daemon start over the
// same row would (rebuild). A claim that records no process has nothing to stop.
func (m *Machine) endNow(ctx context.Context) error {
	if m.claim.Locator == nil {
		return m.ended(ctx, endEnded, stopOwed)
	}
	if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator)}); err != nil {
		return fmt.Errorf("end %s: %w", m.claim.Token, err)
	}
	return m.ended(ctx, endEnded, stopMade)
}

// ended leaves the claim queued with its session kept, the process it ends let go (letGo) and
// what that process ended recorded under cause. The end is written first, and only once that
// write has landed or failed owed does what it ends outside the machine follow (afterRecord): the
// process's capability revoked, its session's registration stopped, and, as stops says, the
// runtime's stop of the process the claim recorded (Runtime.Suspend of the locator read before
// letGo cleared it) and the clean stop of its Envoy session once that stop has returned
// (sessionGone). endNow made the runtime's stop before the record (stopMade), so only the clean
// stop follows it. Every other end that lets a process go — one over a process found gone, a
// relaunch the tree's lifecycle refuses, a root's exit — stops or releases it after the record, best effort:
// a stop the runtime refuses then is logged at Error and recorded as a process possibly running
// (stopUnconfirmed), the end stands, and no clean stop follows it (stopRecorded). An end over a
// process a report found gone holds that clean stop for the record itself, ahead of the runtime's
// stop and whatever that stop answers (stopSent, endOverADeadProcess). An end the store refuses
// acts on none of it: the claim is built again over its row, and the decision answers the
// refusal. A claim that records no process has nothing to stop, and revokes and stops what the
// let-go leaves.
//
// A launch its issue pod's gate holds leaves the gate as this end's at the end of the decision,
// so the start the gate grants next names an end as what ended its wait (endPodPark,
// podEnded).
func (m *Machine) ended(ctx context.Context, cause string, stops endStops) error {
	loc, session, file := cloneLocator(m.claim.Locator), m.claim.Session, m.claim.SessionFile
	after := m.letGo(ctx, cause)
	if loc != nil || stops == releaseAfter {
		s := processStop{loc: loc, made: stops == stopMade, release: stops == releaseAfter}
		if stops != stopSent {
			s.session, s.sessionFile = session, file
		}
		after.stops = []processStop{s}
	}
	// An end spends a queued restart with the process it lets go, as a stop does: the claim is
	// queued for the desired state's next start, which dates its own launch.
	if !m.launchMet() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.claim.State = StateQueued
	if p := m.claim.Pending; p != nil && p.Phase != "" {
		m.endRetires = p.ID
	}
	m.awaitRecord(after)
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.log.Info("supervise: the claim's session ended; the claim is queued with its session kept", "cause", cause)
	return nil
}

// endStops is what an end that lets its claim's process go owes that process once the end's
// record is written (ended): the runtime's stop, and the clean stop of the process's Envoy
// session once that stop has returned (sessionGone).
type endStops int

const (
	// stopOwed owes both: the decision has stopped nothing and sent nothing, and its stop is best
	// effort (a relaunch the tree's lifecycle refuses).
	stopOwed endStops = iota
	// stopSent owes the runtime's stop alone: the decision letting the process go sends the clean
	// stop itself, for a process a report found gone (endOverADeadProcess, ahead of this stop
	// among the acts that wait for the record).
	stopSent
	// stopMade owes the clean stop alone: the decision made the runtime's stop before the record,
	// and a stop the runtime refused ended the decision there (endNow).
	stopMade
	// releaseAfter owes the runtime's release of the claim, in place of the stop, and the clean
	// stop of its Envoy session once that release has returned: the root's exit, which releases its
	// claim as a worker's exit does. It is owed whether or not the claim records a process, since a
	// release ends at the runtime what it holds for a claim that records none (Runtime.Release).
	releaseAfter
)

// endOverADeadProcess ends the session of a claim stored working that no process stands behind:
// the daemon's last report of the process it records found it gone, and the relaunch that would
// have replaced it never ran (endSession, which states when this path is taken).
//
// The task of the dead turn goes back to waiting first, unconfirmed and under its id, exactly
// as a death in a turn takes it back (interrupted): the turn ran, the agent read the task, and
// no process finished it. It carries the note of a pod that ran out of memory where the report
// that found the process gone said so (goneDeath's OutOfMemory), and the claim keeps that report's
// cause of the death for the operator's listing and a failed claim's notices (goneDeath,
// deathCause, Claim.LastDeathCause), as died keeps the death it judges. A take-back the store will
// not write stops everything — nothing is stopped, nothing is sent and the task is left as it
// stands — so the caller's next request takes it back then. What becomes of the death's cause
// turns on the rule: a take-back whose write the rule owes keeps it, a true account of the death,
// and owes the claim write that records it, as died keeps the cause its own failed take-back
// leaves; a take-back the rule refuses puts the last death's cause back, so memory holds what the
// row holds.
//
// The clean stop of the dead process's Envoy session (sessionGone) waits for the end's record, as
// every act outside the machine of a decision that ends its claim's process does: it joins the
// acts that wait for that write (awaitRecord) as a stop already made (processStop.made), ahead of
// the runtime's stop of the process, and goes once the write has landed or failed owed, whatever
// the runtime's stop of a process already dead then answers. ended is told this decision sends it
// (stopSent), so the one end is one stop. An end the store refuses sends none: the claim is built
// again over its row, which still records the process live (settleRefusal), and the next decision
// over that process sends it then.
//
// What the dead process ended is recorded as its death once the take-back has landed (recordEnd,
// endDied, of the same goneDeath): the take-back's own mark is what tells the record that the
// task was taken from the dead turn (Machine.cutTurnOf), and the end's let-go that follows finds
// this launch's record standing and records no end in its place. So the task is sent again saying
// the process died (interruptedTask, relaunchSentence). A take-back that fails records nothing,
// as it changes nothing else.
//
// Nothing is charged: where died judged the death it was charged there, or found to have nothing
// to charge (Claim.DeathCharged), and where the read is the first to find it no judgement ran.
func (m *Machine) endOverADeadProcess(ctx context.Context) error {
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
	return m.ended(ctx, endEnded, stopSent)
}

// freshSessionOf is an asker's fresh session of an agent (RequestFreshSession), one decision
// under the lock: the claim's process, or the launch under way, is let go, the recorded session
// left behind with the record of where it went (Claim.Abandoned, forgottenBy), and a new agent is
// launched (revive). A launch of the claim that waits in the wake pacing keeps its position for
// that launch (keepWakePlace), as the controller's or the operator's stop does, since the fresh
// session's start is the launch the asker wanted at that place: it runs at that place's turn, even
// for the operator, whose launch is otherwise let through unpaced. A queued claim has nothing to
// stop: its session is left behind and the agent launched. A session the claim records but does
// not hold is left only once nothing of its role still leads to the process under it
// (mayForget), which is asked before anything is stopped, so a refusal leaves the claim exactly
// as it was. A claim in a turn is refused, which nothing here cuts off, but for one whose process
// the daemon found gone (deadTurn), which is ended over its dead process first
// (endOverADeadProcess); the table refuses a failed claim, which the asked retry in a new session
// starts again (RequestAskedRetry.FreshSession).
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
		if err := m.endOverADeadProcess(ctx); err != nil {
			return err
		}
	case m.claim.State != StateQueued:
		m.keepWakePlace()
		if err := m.endNow(ctx); err != nil {
			return err
		}
	}
	return m.revive(ctx, "fresh session", exemptWake(ev) && m.keptPlace.IsZero(), nil, StartWork{}, why, nil)
}
