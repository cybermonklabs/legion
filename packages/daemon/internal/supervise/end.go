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
//
// An end that ends a session ends the claim's newest start too, in the end's own write (ended,
// endsItsStart), so neither a run of that start row the outbox still holds nor its launch starts
// the claim after it; a pause's end does not, since the pause's resume starts again what the pause
// ended, and neither does a backlog's end (CutsTurn): the launch gate holds every launch of the
// issue while Dispatch backlog stops it (admitTry), and the issue's return starts again what the
// backlog ended.
func endSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	reason := request.Reason
	if m.pauseEnded(request) && !m.startCutShort() {
		m.log.Info("supervise: the pause this end names has ended; nothing is ended", "pause", request.Pause, "reason", reason)
		return fmt.Errorf("end %s for pause %d: %w", m.claim.Token, request.Pause, ErrPauseEnded)
	}
	if m.claim.State == StateWorking && !m.deadTurn() && !request.CutsTurn {
		m.log.Info("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing", "reason", reason)
		return ErrInTurn
	}
	if request.Pause == 0 && !request.CutsTurn {
		m.endingStart = true
		defer func() { m.endingStart = false }()
	}
	if m.claim.State == StateWorking {
		if !m.deadTurn() {
			m.log.Info("supervise: the end cuts the claim's turn off: a move to backlog freezes its issue's writers", "reason", reason)
			stopped := stopOwed
			if m.claim.Locator != nil {
				if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator), cutsWriters: true}); err != nil {
					return fmt.Errorf("freeze writers of %s: %w", m.claim.Token, err)
				}
				stopped = stopMade
			}
			if m.compacting == nil {
				if err := m.interrupted(ctx, "the daemon ended the session in its turn: the issue moved to backlog", ordinaryEnd); err != nil {
					return fmt.Errorf("take back the task of %s before its end: %w", m.claim.Token, err)
				}
			}
			return m.ended(ctx, daemonEnd, stopped)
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
	return m.endProcess(ctx, request.CutsTurn)
}

// endRunsNothing is the daemon's end of a claim that runs nothing (RequestEnd over a queued or a
// failed claim): no process or launch is under way to stop, but the end still ends the claim's
// work, in one write, as every end does (ended): the boot's relaunch owed ends
// (Claim.RelaunchOwedAt), so neither its retry (TimerBootRelaunch) nor a restart launches the
// claim, and the claim's newest start is ended (endsItsStart). A pause's end and a backlog's end
// end no start, as they end none of a claim they stop (endSession), and one whose pause is no
// longer the open one ends nothing (pauseEnded). A claim whose row already holds both writes
// nothing.
func endRunsNothing(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	if m.pauseEnded(request) {
		return nil
	}
	owed, fence := m.claim.OwedBootRelaunch(), m.claim.StoppedStartRow
	if request.Pause == 0 && !request.CutsTurn {
		m.endsItsStart()
	}
	if !owed && m.claim.StoppedStartRow == fence {
		return nil
	}
	m.claim.RelaunchOwedAt, m.claim.LaunchFrom = time.Time{}, LaunchFrom{}
	m.disarm(TimerBootRelaunch)
	m.log.Info("supervise: the end of a claim that runs nothing ends its newest start and the boot's relaunch owed",
		"reason", request.Reason, "state", m.claim.State, "relaunchOwed", owed, "stoppedStartRow", m.claim.StoppedStartRow)
	return m.persist(ctx)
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
	return m.endProcess(ctx, false)
}

func (m *Machine) endProcess(ctx context.Context, cutsWriters bool) error {
	if m.claim.Locator == nil {
		return m.ended(ctx, daemonEnd, stopOwed)
	}
	if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator), cutsWriters: cutsWriters}); err != nil {
		return fmt.Errorf("end %s: %w", m.claim.Token, err)
	}
	return m.ended(ctx, daemonEnd, stopMade)
}

// ended ends the claim's session: the process it ends is let go (letGo) and what that process
// ended recorded under the cause kind names, the recorded session kept, and the claim left queued
// for whatever start its desired state queues next. It is the one end of a session, whoever asks
// it: the daemon's end and a project pause's (endNow), an end over a process a report found gone
// (endOverADeadProcess), a relaunch the tree's lifecycle refuses, a start whose work the issue
// left (startLeft), a stop and every close (end), and the agent's own exit (exit), a tree root's
// architect's as any worker's. kind is who ends the session (endKind), which names the cause and
// decides whether the end keeps the claim's phase task (endKeepsTask).
//
// The end is written first, and only once that write has landed or failed owed does what it ends
// outside the machine follow (afterRecord): the process's capability revoked, its session's
// registration stopped, and, as stops says, the runtime's act on the process the claim recorded
// (the locator read before letGo cleared it) and the clean stop of its Envoy session once that act
// has returned (sessionGone). A decision that made the runtime's act before the record (stopMade:
// endNow's stop, end's release) leaves only the clean stop to follow it. Every other end stops or
// releases the process after the record, best effort: an act the runtime refuses then is logged at
// Error and recorded as a process possibly running (stopUnconfirmed), the end stands, and no clean
// stop follows it (stopRecorded). An end over a process a report found gone holds that clean stop
// for the record itself, ahead of the runtime's stop and whatever that stop answers (stopSent,
// endOverADeadProcess). An end the store refuses acts on none of it: the claim is built again over
// its row, and the decision answers the refusal. A claim that records no process has nothing to
// stop, and revokes and stops what the let-go leaves; an exit releases its claim all the same
// (releaseAfter).
//
// What the end leaves of the claim is what the store's write leaves of its row, so memory holds
// what the row holds:
//
//   - The move into queued from another state ends the message mark, which the store's write
//     clears (store.PutClaim): the start that brings the claim back marks afresh. A claim already
//     queued keeps its mark, as its row does.
//   - The phase task the end finds the claim holding is kept or retired by who ends the session
//     (endKeepsTask): one the end retires is retired after it by settle (Machine.endRetires), so
//     the next start of the claim is handed the task its start brings, never the old one. The
//     claim records which (Claim.EndKeptTask), so a build from the stored claim after a restart
//     keeps or retires the task as the end did (endRetiresOf).
//   - The update round stays: only the round's end forgets any part of it (clearUpdate). The round
//     passes over a claim whose session ended (Claim.PassedOverByRound), and its end reads the
//     claim's part in it (UpdateLeftRound, the answer) for the work its pod took.
//   - The sign-off mark stays: a pause's start carries it on to the launch the pause stopped, and
//     only a failure or a start whose work the issue left ends it (Claim.SignOffMarked).
//   - A queued restart is spent with the process the end lets go: the claim is queued for the
//     desired state's next start, which dates its own launch.
//   - The boot's relaunch owed ends with the let-go (Claim.RelaunchOwedAt, letGo), and an end of
//     the claim's work — a stop, a close, or the daemon's end of its session that neither a pause
//     nor a backlog asked (endingStart) — ends the claim's newest start too (endsItsStart), in this
//     one write.
//
// A launch its issue pod's gate holds leaves the gate as this end's at the end of the decision,
// so the start the gate grants next names an end as what ended its wait (endPodPark,
// podEnded).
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
	if kind == stopEnd || kind == closeEnd || m.endingStart {
		m.endsItsStart()
	}
	m.claim.EndKeptTask = m.endKeepsTask(kind)
	if p := m.claim.Pending; p != nil && p.Phase != "" && !m.claim.EndKeptTask {
		m.endRetires = p.ID
	}
	m.awaitRecord(after)
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.log.Info("supervise: the claim's session ended; the claim is queued with its session kept", "cause", cause)
	return nil
}

// endsItsStart is the fence an end of the claim's work raises (ended, endRunsNothing): the newest
// start run against the claim (Claim.LastStartRow) is the newest one an end ended
// (Claim.StoppedStartRow), so a run of that start row the outbox still holds launches nothing
// (StartedBy), and neither does that start's launch (admitTry). The fence only rises: lowering it
// would let an older start row run again.
func (m *Machine) endsItsStart() {
	m.claim.StoppedStartRow = max(m.claim.StoppedStartRow, m.claim.LastStartRow)
}

// endKind is who ends the claim's session (ended). It names the cause what the ended process was
// doing is recorded under (cause, endedwork.go), and it decides whether the end keeps the task of
// the claim's phase it finds the claim holding (endKeepsTask).
type endKind int

const (
	// daemonEnd is an end the daemon makes on its own: its end of the session and a project
	// pause's (endNow), a relaunch the tree's lifecycle refuses (relaunchRefused) and a start whose
	// work the issue left (startLeft). Its cause is endEnded.
	daemonEnd endKind = iota
	// deadEnd is an end over a process a report found gone (endOverADeadProcess), which the
	// daemon's end of the claim and a fresh session both make. Its cause is endEnded, as the
	// daemon's own end's is, and unlike that end it keeps the task it took back from the dead turn
	// (endKeepsTask).
	deadEnd
	// stopEnd is an asker's stop (stop): the operator's, the controller's or the daemon's
	// RequestStop. Its cause is the stop's own, endStopped.
	stopEnd
	// closeEnd is a close: the workflow's of the tree or of an issue, the operator's, and the
	// spawn's retire of a claim it stored but did not launch (end). Its cause is noEnd: a close
	// ends the claim's work on purpose, so a record left on it would tell a later start of the
	// claim that work it ended on purpose was lost.
	closeEnd
	// exitEnd is the agent's own exit (exit). Its cause is noEnd, as a close's is: the exit is the
	// agent's own end of its work.
	exitEnd
)

// cause is the cause an end of kind records what its process ended under (letGo).
func (k endKind) cause() string {
	switch k {
	case stopEnd:
		return endStopped
	case closeEnd, exitEnd:
		return noEnd
	}
	return endEnded
}

// endKeepsTask is whether an end of kind keeps the task of the claim's phase it finds the claim
// holding, for the start that brings the claim back, rather than retiring it after the end
// (Machine.endRetires). A worker's stop keeps it, so the operator's retry sends it, the task the
// provider-error ladder kept among them (R3, scripts/e2e/provider-error-retry.sh); a worker's exit
// keeps it, so the worker started again is sent it again; every close keeps it, so the start of
// the tree's re-admission gives the claim that task once; and an end over a process a report found
// gone keeps the task it took back from the dead turn, so the relaunch sends it again marked
// interrupted (endOverADeadProcess). A tree root's stop and exit end the root's phase, and every
// other end the daemon makes on its own ends the claim's: each of those retires it, so the next
// start is handed the task its start brings, never the finished one
// (TestEveryEndOfASessionKeepsOrRetiresThePhaseTaskByWhoEndsIt).
func (m *Machine) endKeepsTask(kind endKind) bool {
	switch kind {
	case closeEnd, deadEnd:
		return true
	case stopEnd, exitEnd:
		return !m.claim.treeRoot()
	}
	return false
}

// endStops is the runtime's act an end owes the process it lets go once the end's record is
// written (ended): a stop or a release, and the clean stop of the process's Envoy session once that
// act has returned (sessionGone).
type endStops int

const (
	// stopOwed owes both: the decision has stopped nothing and sent nothing, and its stop is best
	// effort (a relaunch the tree's lifecycle refuses, a start whose work the issue left).
	stopOwed endStops = iota
	// stopSent owes the runtime's stop alone: the decision letting the process go sends the clean
	// stop itself, for a process a report found gone (endOverADeadProcess, ahead of this stop
	// among the acts that wait for the record).
	stopSent
	// stopMade owes the clean stop alone: the decision made the runtime's act before the record —
	// endNow's stop, end's release — and an act the runtime refused ended the decision there.
	stopMade
	// releaseAfter owes the runtime's release of the claim, in place of the stop, and the clean
	// stop of its Envoy session once that release has returned: the agent's own exit (exit). It is
	// owed whether or not the claim records a process, since a release ends at the runtime what it
	// holds for a claim that records none (Runtime.Release).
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
// this launch's record standing and records no end in its place. The end keeps the task (deadEnd,
// endKeepsTask), and the claim records that it did (Claim.EndKeptTask), so a build from the store
// keeps it too. So the task is sent again saying the process died (interruptedTask,
// relaunchSentence). A take-back that fails records nothing, as it changes nothing else.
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
	return m.ended(ctx, deadEnd, stopSent)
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
// starts again (RequestAskedRetry.FreshSession). In the window after a refused claim write the
// fresh session is not made, and nothing is stopped for it: its launch would wait for the window's
// end (revive), and no one makes it then, so the asker is answered the window's wait
// (writesHeldUntil) with the agent still running, and asks again.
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
	if until, waits := m.writesWait(); waits {
		return m.writesHeld(until)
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
	return m.revive(ctx, "fresh session", exemptWake(ev) && m.keptPlace.IsZero(), nil, StartWork{}, why, AskedLaunch(), nil)
}
