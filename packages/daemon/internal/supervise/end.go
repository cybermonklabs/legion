package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var ErrInTurn = wait.New("the claim's agent is in a turn, and the daemon's end cuts off no turn")

var ErrPauseEnded = errors.New("the pause this end names has ended, so nothing was ended")

var errTreeLeft = errors.New("the claim starts in another tree than the one this end was decided in")

func endFenced(c Claim, request RequestEnd) bool {
	if request.PodUID != "" && locatorPod(c.Locator) != request.PodUID {
		return true
	}
	if request.StartRow > 0 && request.StartRow < c.LastStartRow {
		return true
	}
	at := request.TurnStart
	return at != nil && c.LastTurnStart.Truncate(time.Microsecond).After(*at)
}

func (m *Machine) leftTree(request RequestEnd, now string) bool {
	if request.Tree == "" || request.Tree == now {
		return false
	}
	m.log.Info("supervise: the claim has left the tree this end was decided in; nothing is ended", "reason", request.Reason,
		"decidedIn", request.Tree, "tree", now)
	return true
}

func endQueuedSession(m *Machine, ctx context.Context, ev Event) error {
	owed, err := m.readBootRelaunch(ctx)
	if err != nil {
		return err
	}
	if !owed {
		return dropStoppedTurn(m, ctx, ev)
	}
	return endSession(m, ctx, ev)
}

func dropStoppedTurn(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	if !request.dropsTurn() || endFenced(m.claim, request) || m.leftTree(request, m.claim.Tree) ||
		m.endNamesAnotherStart(request) || !m.dropTurn() {
		return nil
	}
	return m.persist(ctx)
}

func endSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	m.askEnd(askedEnd(request))
	if endFenced(m.claim, request) || m.leftTree(request, m.claim.Tree) || m.endNamesAnotherStart(request) {
		return nil
	}
	if request.ProjectRelease && m.launchRecordsNoProcess() {
		if why := m.unprovenLaunch(ctx); why != "" {
			m.log.Warn("supervise: the project release's end leaves a launch it cannot prove made no process",
				"generation", m.claim.Generation, "detail", why)
			return &RefusedError{State: m.claim.State, Request: "end", Err: errors.New(why)}
		}
	}
	reason := request.Reason
	cutShort := m.endCutStartShort(request)
	if m.pauseEnded(request) && !cutShort {
		m.log.Info("supervise: the pause this end names has ended; nothing is ended", "pause", request.Pause, "reason", reason)
		return fmt.Errorf("end %s for pause %d: %w", m.claim.Token, request.Pause, ErrPauseEnded)
	}
	kind, cut := daemonEnd, "the daemon ended the session in its turn: "+reason
	if request.ProjectRelease {
		kind, cut = releaseEnd, "the daemon ended the session in its turn: the project release's bound passed"
	}
	release := request.Release && !request.ProjectRelease
	if m.claim.State == StateWorking && !m.deadTurn() && !request.CutsTurn {
		m.log.Info("supervise: the daemon's end reached a claim in a turn; it cuts off no turn and changes nothing", "reason", reason)
		return ErrInTurn
	}
	if request.dropsTurn() {
		m.dropTurn()
	}
	if m.claim.State == StateWorking {
		if !m.deadTurn() {
			m.log.Info("supervise: the end cuts the claim's turn off", "reason", reason, "projectRelease", request.ProjectRelease)
			if m.compacting == nil {
				if err := m.interrupted(ctx, cut, ordinaryEnd); err != nil {
					return fmt.Errorf("take back the task of %s before its end: %w", m.claim.Token, err)
				}
			}
			return m.endNow(ctx, kind, release)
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
	m.arm(TimerPause, m.deps.Timeouts.Probe, "")
	if m.claim.State == StateQueued {
		if m.owedWrite != nil {
			m.log.Warn("supervise: the write of the end of the start it cut short failed; the claim's next decision, at the probe interval at the latest, writes the end again",
				"pause", request.Pause, "retry", m.deps.Timeouts.Probe, "error", err)
		}
		return err
	}
	if m.launchRecordsNoProcess() {
		m.startMu.Lock()
		m.startStopped = true
		m.startMu.Unlock()
	}
	m.cutShortEnd = &request
	m.log.Warn("supervise: the end of the start it cut short failed; the claim's next decision, at the probe interval at the latest, ends it again",
		"pause", request.Pause, "state", m.claim.State, "retry", m.deps.Timeouts.Probe, "error", err)
	return err
}

func (m *Machine) endCutShortAgain(ctx context.Context) error {
	request := m.cutShortEnd
	m.cutShortEnd = nil
	if request == nil || !m.endCutStartShort(*request) {
		return nil
	}
	m.log.Info("supervise: ending again the start an end cut short", "pause", request.Pause, "reason", request.Reason)
	return endSession(m, ctx, *request)
}

func (m *Machine) oweLaunchOfPauseEnd(ctx context.Context, request RequestEnd, cutShort bool) error {
	if request.Pause == 0 || !m.pauseEndOwesLaunch() {
		return nil
	}
	if cutShort && m.pauseEnded(request) {
		m.oweLaunchAfterTheResume(request.Pause)
		return nil
	}
	err := m.owePauseLaunch(ctx, request.Pause)
	if cutShort && errors.Is(err, ErrPauseEnded) {
		m.oweLaunchAfterTheResume(request.Pause)
		return nil
	}
	if err != nil {
		return fmt.Errorf("end %s for pause %d: %w", m.claim.Token, request.Pause, err)
	}
	return nil
}

func (m *Machine) oweLaunchAfterTheResume(pause int64) {
	if m.deps.PauseLaunchOwed == nil || claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree) {
		m.log.Info("supervise: the pause ended while its end cut the claim's start short; the start is ended, and the pause owes it nothing",
			"pause", pause)
		return
	}
	m.pauseOwed = pause
	m.log.Info("supervise: the pause ended while its end cut the claim's start short, so the pause owes that start its launch",
		"pause", pause)
}

func (m *Machine) pauseEndOwesLaunch() bool {
	p := m.claim.Pending
	return m.claim.BootRelaunchOwed || m.launchMet() || slices.Contains(booting, m.claim.State) || m.claim.DeathCharged ||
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

func (m *Machine) endCutStartShort(request RequestEnd) bool {
	if request.Pause != 0 && m.releaseCutTheStart() {
		return false
	}
	return m.startCutShort()
}

func (m *Machine) releaseCutTheStart() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.cutStartAttempt != "" && m.cutStartAttempt == m.startAttempt
}

func (m *Machine) endNow(ctx context.Context, kind endKind, release bool) error {
	if m.claim.Locator == nil {
		if _, err := m.checkUnlocatedTmuxTaskScope(ctx); err != nil {
			return err
		}
		return m.ended(ctx, kind, stopOwed)
	}
	if err := m.stopAction(ctx, processStop{loc: cloneLocator(m.claim.Locator), release: release}); err != nil {
		return fmt.Errorf("end %s: %w", m.claim.Token, err)
	}
	return m.ended(ctx, kind, stopMade)
}

func (m *Machine) ended(ctx context.Context, kind endKind, stops endStops) error {
	cause := kind.cause()
	if asked := m.endCauseOf(kind); asked != nil {
		m.recordEndCause(*asked)
	}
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
	m.claim.State, m.claim.BootRelaunchOwed = StateQueued, false
	m.claim.BootRelaunchCancelled = true
	m.cutShortEnd = nil
	m.claim.EndKeptTask = m.endKeepsTask(kind)
	if kind != exitEnd {
		m.claim.ArchitectExitStep = ""
	}
	m.claim.ProjectReleaseStopped = kind == releaseEnd
	if kind == closeEnd || kind == exitEnd {
		m.dropTurn()
	}
	if kind == askedStopEnd {
		m.claim.StoppedStartRow = stopMarkOf(max(m.stopRow, m.claim.LastStartRow))
		m.stopRow = 0
	}
	if p := m.claim.Pending; p != nil && p.Phase != "" && !m.claim.EndKeptTask {
		m.endRetires = p.ID
	}
	m.awaitRecord(after)
	write := m.persist
	if kind == releaseEnd && m.claim.UpdateRound != "" {
		write = m.leaveRoundForRelease
	}
	switch stored := write; {
	case kind == askedStopEnd && m.claim.Role == claim.RoleArchitect && !m.claim.treeRoot():
		write = func(ctx context.Context) error { return m.durableWrite(ctx, StateQueued, stored) }
	case m.endReportsOver(kind):
		write = func(ctx context.Context) error { return m.overWrite(ctx, stored) }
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
	stopEnd
	closeEnd
	exitEnd
	// askedStopEnd is the stop a person (legion claims stop) or the project's controller asked for. It ends the
	// session as stopEnd does, and it also marks the claim stopped (Claim.StopHolds), so that no start route
	// starts the role again until a start that lifts the mark.
	askedStopEnd
)

// StopHolds reports whether the stop mark that a person's or the controller's stop wrote still holds. A stop
// writes StoppedStartRow as an outbox row id it takes past every id handed out before it (Deps.StopRow), or the
// claim's own last start row when that is later or no row id was taken, and -1 for a claim with neither. A start
// row at or below the mark was queued before the stop: running it raises LastStartRow to no more than the mark,
// so the mark still holds and the start is refused (R36, "No older queued start, wait or retry starts stopped
// work"). A start row written after the stop raises LastStartRow past the mark and lifts it, as does an asked
// retry or an asked fresh session. While it holds, the message wake, a person's answer, the boot and admission's
// owed entry write no start for the claim.
func (c Claim) StopHolds() bool {
	return c.StoppedStartRow != 0 && c.LastStartRow <= max(c.StoppedStartRow, 0)
}

func stopMarkOf(row int64) int64 {
	if row > 0 {
		return row
	}
	return -1
}

// ErrStopHolds refuses a start of a claim a person or the controller stopped while its stop mark holds
// (Claim.StopHolds). It is a kind of ErrStartStopped, so the outbox finishes the row without acting.
var ErrStopHolds = fmt.Errorf("%w: a person or the controller stopped the claim, and no start written after the stop has reached it", ErrStartStopped)

func (m *Machine) stopHeldStart(request string) error {
	if !m.claim.StopHolds() {
		return nil
	}
	m.log.Info("supervise: a person or the controller stopped this claim, and this start was written before the stop; it starts nothing",
		"request", request, "lastStartRow", m.claim.LastStartRow, "stoppedStartRow", m.claim.StoppedStartRow)
	return fmt.Errorf("%s %s: %w", request, m.claim.Token, ErrStopHolds)
}

var ErrStartSuperseded = fmt.Errorf("%w: the claim holds its task and stands at a start written after this one", ErrStartStopped)

func (m *Machine) supersededStart(ctx context.Context, request string, row int64, start StartWork) error {
	if row <= 0 || row >= m.claim.LastStartRow || !m.claim.SessionOfAnotherAgent(start.Agent) {
		return nil
	}
	held, err := m.claimHoldsTask(ctx)
	if err != nil || !held {
		return err
	}
	m.log.Info("supervise: this start was written before the start its claim stands at, and the claim holds its task; it starts nothing",
		"request", request, "row", row, "lastStartRow", m.claim.LastStartRow, "agent", start.Agent, "sessionAgent", m.claim.SessionAgent)
	return fmt.Errorf("%s %s: %w", request, m.claim.Token, ErrStartSuperseded)
}

func (m *Machine) claimHoldsTask(ctx context.Context) (bool, error) {
	if p := m.claim.Pending; p != nil && p.TaskLaunch != nil {
		return true, nil
	}
	if m.deps.TaskClaim == nil {
		return false, nil
	}
	return m.deps.TaskClaim(ctx, m.claim.Token)
}

// LiftStop clears a claim's recorded stop.
func (m *Machine) LiftStop(ctx context.Context) error {
	return m.liftStopAt(ctx, nil)
}

// LiftStopBefore lifts a held stop only when the take was reserved after its outbox position.
func (m *Machine) LiftStopBefore(ctx context.Context, takePosition int64) error {
	return m.liftStopAt(ctx, &takePosition)
}

func (m *Machine) liftStopAt(ctx context.Context, takePosition *int64) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if takePosition != nil && m.claim.StopHolds() && *takePosition <= max(m.claim.StoppedStartRow, 0) {
		return ErrStopHolds
	}
	if m.claim.StoppedStartRow == 0 {
		return nil
	}
	m.log.Info("supervise: a new task lifts the stop of this claim", "lastStartRow", m.claim.LastStartRow,
		"stoppedStartRow", m.claim.StoppedStartRow)
	if err := m.liftStop(ctx); err != nil {
		return err
	}
	return m.persist(ctx)
}

// liftStop lifts the claim's stop mark (StopHolds) for a start written after the stop. The store keeps the greater
// of its stored mark and a claim write's, so that a save from a snapshot older than a stop does not lower it; the
// lift is therefore its own write (Deps.LiftStop), made before the mark leaves the claim.
func (m *Machine) liftStop(ctx context.Context) error {
	mark := m.claim.StoppedStartRow
	if mark == 0 {
		return nil
	}
	if m.deps.LiftStop != nil {
		if err := m.deps.LiftStop(ctx, m.claim.Token, mark); err != nil {
			return fmt.Errorf("lift the stop mark %d of %s: %w", mark, m.claim.Token, err)
		}
	}
	m.claim.StoppedStartRow = 0
	return nil
}

// askedStopKind is the end a stop asked by by makes: a person's or the controller's stop marks the claim
// stopped, except the daemon's own controller, which its keeper starts again.
func (m *Machine) askedStopKind(ctx context.Context, by Asker) (endKind, error) {
	if by == AskedByDaemon || m.claim.Role == claim.RoleController {
		return stopEnd, nil
	}
	m.stopRow = 0
	if m.deps.StopRow != nil {
		row, err := m.deps.StopRow(ctx)
		if err != nil {
			return stopEnd, fmt.Errorf("stop %s: read the outbox's last row, which the stop mark holds back: %w", m.claim.Token, err)
		}
		m.stopRow = row
	}
	return askedStopEnd, m.requestUnlocatedTaskScopeStop(ctx)
}

func (m *Machine) requestUnlocatedTaskScopeStop(ctx context.Context) error {
	c := m.claim
	_, tmux := m.deps.Runtime.(runtime.TaskProcessStartFencer)
	st := m.scopeStore()
	if !tmux || st == nil || c.Generation == 0 || c.Locator != nil {
		return nil
	}
	scope, found, err := st.ReadExecutionScope(ctx, c.Token, c.Generation)
	if err != nil || !found || scope.Locator != nil || !scope.EndedAt.IsZero() {
		return err
	}
	if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
		return err
	}
	m.claim.UnresolvedExecutionScopes, m.claim.ExecutionStopOwed = true, true
	return nil
}

func (k endKind) cause() string {
	switch k {
	case stopEnd, askedStopEnd:
		return endStopped
	case closeEnd, exitEnd:
		return noEnd
	}
	return endEnded
}

func (m *Machine) endKeepsTask(kind endKind) bool {
	switch kind {
	case closeEnd, deadEnd, releaseEnd:
		return true
	case stopEnd, askedStopEnd, exitEnd:
		return !m.claim.treeRoot()
	}
	return false
}

// endReportsOver reports whether an end's write reports the claim's durable state where the write leaves the claim
// over (ClaimOver): a stop of a worker or an architect, its own exit or another end of its process, or the daemon's
// end of its session, on a done issue. The claim then runs no process, and a claim that holds task custody is not
// launched again on a done issue but to start the issue's own retro task (RetroAfterClose), whose new launch a
// release does not stop, so the daemon's task observation of that state wakes the issue's task reconcile, which
// releases a task the claim no longer works; an architect's claim holds an owner's task so. An end that leaves the
// claim queued on an open issue reports nothing, as before. The controller's claim has no issue and holds no task; a
// child architect's asked stop reports in any case (ended).
func (m *Machine) endReportsOver(kind endKind) bool {
	if m.claim.Role == claim.RoleController {
		return false
	}
	return kind == stopEnd || kind == askedStopEnd || kind == exitEnd || kind == daemonEnd
}

// overWrite makes the claim write write and reports the claim's queued state where the store answers that the write
// left it over. A write the database did not take owes that report to the write that lands, which makes it only
// where its own answer is over (makeOwedReports).
func (m *Machine) overWrite(ctx context.Context, write func(context.Context) error) error {
	if err := write(ctx); err != nil {
		if m.owedWrite != nil {
			m.owedWrite.reports = append(m.owedWrite.reports, owedReport{state: StateQueued, claim: copyClaim(m.claim), ifOver: true})
		}
		return err
	}
	if ClaimOver(&m.claim) {
		m.report(copyClaim(m.claim), StateQueued)
	}
	return nil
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
	m.askEnd(askedEnd(request))
	if err := askedBy(m, "fresh session", request.By); err != nil {
		return err
	}
	why, err := forgottenBy(request.By)
	if err != nil {
		return &RefusedError{State: m.claim.State, Request: "fresh session", Err: err}
	}
	if _, err := m.mayForget(ctx, "fresh session"); err != nil {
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
	session := reviveSession{replacementReason: why, newCodexHome: true, liftsStop: true}
	return m.revive(ctx, "fresh session", exemptWake(ev) && m.keptPlace.IsZero(), true, nil, StartWork{}, session, nil)
}
