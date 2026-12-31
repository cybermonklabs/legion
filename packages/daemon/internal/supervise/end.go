package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var ErrInTurn = wait.New("the claim's agent is in a turn, and the daemon's end cuts off no turn")

var ErrPauseEnded = errors.New("the pause this end names has ended, so nothing was ended")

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

// ErrEndOutdated refuses an end decided on a run the claim no longer holds: since the end was decided, the
// claim moved to another tree, started another process generation, or, for a close that names its row, was started
// again by a start written after it. The end cuts and ends nothing; its sender reads the claim again and decides anew.
var ErrEndOutdated = errors.New("the claim moved to another tree, started another process generation or was started again after this end was decided")

// endRun is the run of its claim an end was decided on. The zero endRun names none: only this package's
// tests send such an end, since every sender in the daemon and the API names one (the daemon's
// TestEverySenderOfAnEndNamesTheRunItWasDecidedOn).
type endRun struct {
	kind       runKind
	tree       string
	generation uint64
	// row is the outbox row a close was decided at (DecidedAt), or 0 where the end names none.
	row int64
}

type runKind int

const (
	runUnnamed runKind = iota
	// runAny stops whatever run the claim holds, in any tree, as a project release's or a project pause's end must.
	runAny
	// runOf is the claim's tree and process generation.
	runOf
	// runInTree is the claim's tree alone: a tree's close ends every run of the claim in that tree.
	runInTree
)

// Of names on the end the run of c it was decided on: c's claim, tree and process generation. The machine refuses
// the end with ErrEndOutdated, before it cuts a start in flight and again under its lock, once the claim is in
// another tree or at another generation, so an end decided on one run never ends the run that came after it.
func (r RequestEnd) Of(c Claim) RequestEnd {
	r.Claim, r.run = c.Token, endRun{kind: runOf, tree: c.Tree, generation: c.Generation}
	return r
}

// AnyRun names on the end any run of its claim: the end stops whatever the claim runs, in whatever tree.
func (r RequestEnd) AnyRun() RequestEnd {
	r.run = endRun{kind: runAny}
	return r
}

// In names on the close the tree it was decided on. The machine refuses the close with ErrEndOutdated once the claim
// is in another tree, so the close of a tree never ends the run of a claim that moved out of it.
func (r RequestTreeClose) In(tree string) RequestTreeClose {
	r.run.kind, r.run.tree = runInTree, tree
	return r
}

// DecidedAt names on a close that In names the outbox row it was decided at. The machine refuses the close with
// ErrEndOutdated once the claim stands at a later start row, so a tree's close never ends a run that a start written
// after the close began, such as the retro of a child whose own close came after its root's.
func (r RequestTreeClose) DecidedAt(row int64) RequestTreeClose {
	r.run.row = row
	return r
}

// replacedRun is a run of the claim that a start replaced while the run went on: the claim's tree and process
// generation when the start began, and the generation the start wrote. An end decided on that run stands for the
// start and for the run the start wrote, as every end did before ends named their run: a sender that read the claim
// while the start was in flight saw the run the start replaces.
type replacedRun struct {
	tree     string
	from, to uint64
}

// carries reports whether an end decided on run stands for the claim at generation because the start that wrote
// generation replaced run.
func (r *replacedRun) carries(run endRun, generation uint64) bool {
	return r != nil && r.to != 0 && r.tree == run.tree && r.from == run.generation && generation == r.to
}

// endOutdated is the one judgment of an end's run: it refuses the request with ErrEndOutdated unless run is the
// claim's run in tree at generation, or, for a close, the claim's run in tree. next also takes the generation after
// run's: a start in flight that an end cut can write it after the cut, and that start was the end's run when the end
// cut it. replaced, where given, also takes the generation a start wrote that replaced run while it went on. A run
// that names its row is also refused once startRow, the outbox row the claim's run started from, is later.
func endOutdated(request string, run endRun, state ClaimState, tree string, generation uint64, startRow int64, next bool, replaced *replacedRun) error {
	if run.kind != runOf && run.kind != runInTree {
		return nil
	}
	var why string
	switch {
	case tree != run.tree:
		why = fmt.Sprintf("it was decided on the claim in tree %s, and the claim is in tree %s", run.tree, tree)
	case run.row > 0 && startRow > run.row:
		why = fmt.Sprintf("it was decided at outbox row %d, and a start written at row %d started the claim again", run.row, startRow)
	case run.kind == runOf && generation != run.generation && (!next || generation != run.generation+1) && !replaced.carries(run, generation):
		why = fmt.Sprintf("it was decided on process generation %d, and the claim is at generation %d", run.generation, generation)
	default:
		return nil
	}
	return &RefusedError{State: state, Request: request, Err: fmt.Errorf("%w: %s", ErrEndOutdated, why)}
}

// endRunOf is the request name and the run an end names, and the zero endRun for any other event.
func endRunOf(ev Event) (string, endRun) {
	switch named := ev.(type) {
	case RequestEnd:
		return "end", named.run
	case RequestTreeClose:
		return "close", named.run
	}
	return "", endRun{}
}

func endQueuedSession(m *Machine, ctx context.Context, ev Event) error {
	owed, err := m.readBootRelaunch(ctx)
	if err != nil {
		return err
	}
	if !owed {
		return nothingToDo(m, ctx, ev)
	}
	return endSession(m, ctx, ev)
}

func endSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestEnd)
	m.askEnd(askedEnd(request))
	if endFenced(m.claim, request) || m.endNamesAnotherStart(request) {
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
		return m.ended(ctx, kind, stopOwed)
	}
	if err := m.makeStop(ctx, processStop{loc: cloneLocator(m.claim.Locator), release: release}); err != nil {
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
	if kind == askedStopEnd && m.claim.Role == claim.RoleArchitect && !m.claim.treeRoot() {
		stored := write
		write = func(ctx context.Context) error { return m.durableWrite(ctx, StateQueued, stored) }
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
	if m.deps.StopRow == nil {
		return askedStopEnd, nil
	}
	row, err := m.deps.StopRow(ctx)
	if err != nil {
		return stopEnd, fmt.Errorf("stop %s: read the outbox's last row, which the stop mark holds back: %w", m.claim.Token, err)
	}
	m.stopRow = row
	return askedStopEnd, nil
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
