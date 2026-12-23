package supervise

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (m *Machine) repoint(ctx context.Context, observation runtime.Observation) error {
	incarnation := noProcessRecorded
	if loc := m.claim.Locator; loc != nil {
		incarnation = loc.Incarnation
	}
	m.log.Warn("supervise: the process is alive at a stale address; replacing it with one at the current address",
		"incarnation", incarnation, "detail", observation.Detail)
	_, err := m.replaceProcess(ctx, "the process at a stale address is replaced mid-turn", ordinaryEnd, endRepointed)
	return err
}

func (m *Machine) holdRepoint(observation runtime.Observation) {
	if m.turnRepoint == nil {
		m.log.Info("supervise: the process runs a role profile a process launched now is not handed; its relaunch waits for the agent's turn to end",
			"incarnation", observation.Locator.Incarnation, "detail", observation.Detail)
	}
	m.turnRepoint = &observation
}

func (m *Machine) displaced(ctx context.Context, observation runtime.Observation) error {
	m.recordDisplaced(ctx, observation, endDisplaced, false)
	m.markDisplaced()
	if err := m.interrupted(ctx, displacedMidTurn, observation.OutOfMemory); err != nil {
		return err
	}
	written := m.persist(ctx)
	_, err := m.replaceProcess(ctx, displacedMidTurn, observation.OutOfMemory, endDisplaced)
	return errors.Join(written, err)
}

func (m *Machine) recordDisplaced(ctx context.Context, observation runtime.Observation, cause string, fromOutside bool) {
	incarnation, process := noProcessRecorded, noProcessRecorded
	if loc := m.claim.Locator; loc != nil {
		incarnation, process = loc.Incarnation, loc.Label()
	}
	m.log.Warn("supervise: the process was displaced through no fault of its own, its pod replaced by the daemon, its pod ended by something outside it, or it another runtime's process this daemon takes over; relaunching it uncharged",
		"incarnation", incarnation, "process", process, "observed", string(observation.Kind),
		"podEndReading", string(observation.EndReading), "detail", observation.Detail, "cause", cause)
	m.recordGoneEnd(ctx, cause, "", fromOutside, !fromOutside, false)
}

const displacedMidTurn = "the process was displaced mid-turn, its pod replaced by the daemon, its pod ended by something outside it, or it another runtime's process this daemon takes over"

// ErrPodReplacementStale is HoldForPodReplacement finding that the claim no longer records the
// process, or the round's opening, that the replacement's last word read: the claim moved on, and
// that read is no word of it now.
var ErrPodReplacementStale = errors.New("the claim no longer records the process or the round the pod replacement read")

type PodReplacementHold struct {
	Operation   string
	Incarnation string
	PodUID      string
}

func (h PodReplacementHold) Matches(loc *runtime.Locator) bool {
	return h.Operation != "" && h.Incarnation != "" && h.PodUID != "" && loc != nil &&
		loc.Incarnation == h.Incarnation && loc.Sandbox != nil && loc.Sandbox.PodUID == h.PodUID
}

// HoldForPodReplacement holds incarnation, the claim's process in round's pod, for the update
// round's replacement whose record is operation. Until the replacement's end lets that process go
// (letGo, which the displacement reaches) or the daemon releases the hold (RoundHoldReleased), a
// confirmed task outlives the end of its turn (settle) and nothing is sent (sendPending). The
// suspension ends the process with a signal, and the dying agent reports the end of the turn it was
// in before the runtime reports the process gone: retired at that end, the task would be lost,
// where held it is the displacement's to take back for the relaunch (displaced, interrupted). The
// hold takes nothing back itself, so a replacement that takes nothing leaves the task exactly as
// its turn left it.
//
// The runtime holds the pod's launch turn, so waiting on a machine's launch would deadlock.
// A missing write acknowledgement refuses suspension but retains a conservative memory hold.
func (m *Machine) HoldForPodReplacement(ctx context.Context, round string, opened time.Time, incarnation, operation string) error {
	if !m.mu.TryLock() {
		return ErrMachineBusy
	}
	defer m.mu.Unlock()
	loc := m.claim.Locator
	if loc == nil || loc.Incarnation != incarnation || loc.Sandbox == nil || PodRound(loc.Sandbox.PodUID) != round || operation == "" {
		return ErrPodReplacementStale
	}
	if !opened.IsZero() && (m.claim.UpdateRound != round || m.claim.UpdateOpenedAt == nil || !m.claim.UpdateOpenedAt.Equal(opened)) {
		return ErrPodReplacementStale
	}
	hold := PodReplacementHold{Operation: operation, Incarnation: incarnation, PodUID: loc.Sandbox.PodUID}
	if m.claim.PodReplacement != (PodReplacementHold{}) && m.claim.PodReplacement != hold {
		return ErrPodReplacementStale
	}
	m.claim.PodReplacement = hold
	m.publish()
	held, err := m.deps.Store.HoldPodReplacement(ctx, m.claim.Token, round, opened, hold)
	if err != nil {
		return err
	}
	if !held {
		return ErrPodReplacementStale
	}
	return nil
}

func (m *Machine) podReplacementHolds() bool {
	return m.claim.PodReplacement.Matches(m.claim.Locator)
}

func roundHoldReleased(m *Machine, ctx context.Context, ev Event) error {
	released := ev.(RoundHoldReleased)
	if m.claim.PodReplacement != released.Hold {
		return nil
	}
	m.claim.PodReplacement = PodReplacementHold{}
	if err := m.settle(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func (m *Machine) endedFromOutside(ctx context.Context, observation runtime.Observation) error {
	decided := m.claim.decidedFromOutside()
	m.log.Info(continuedFromOutsideLine, "starting", slices.Contains(unready, m.claim.State), "detail", observation.Detail)
	m.recordDisplaced(ctx, observation, endFromOutside, true)
	if err := m.interrupted(ctx, displacedMidTurn, observation.OutOfMemory); err != nil {
		return err
	}
	var written error
	if !decided {
		m.claim.DeathCharged = true
		if m.turnOpen() {
			m.closeEndedTurn()
		}
		m.markFromOutside()
		written = m.persist(ctx)
	}
	_, err := m.replaceProcess(ctx, displacedMidTurn, observation.OutOfMemory, endFromOutside)
	return errors.Join(written, err)
}

func (m *Machine) markFromOutside() {
	held := &m.claim.EndedWork
	if held.Cause == "" || held.Generation != m.claim.Generation {
		m.leaveRecord(EndedWork{Cause: endFromOutside, FromOutside: true})
		return
	}
	if held := m.unjudgedRecord(); held != nil {
		held.retype(m.deps.Clock.Now(), endFromOutside, "")
		m.carried.ended = false
	}
	held.FromOutside = true
}

func (m *Machine) markDisplaced() {
	if m.claim.DeathCharged {
		return
	}
	if held := m.unjudgedRecord(); held != nil {
		held.retype(m.deps.Clock.Now(), endDisplaced, "")
		held.Displaced = true
		m.carried.ended = false
		return
	}
	if held := m.claim.EndedWork; held.Cause != "" && held.Generation == m.claim.Generation {
		return
	}
	m.leaveRecord(EndedWork{Cause: endDisplaced, Displaced: true})
}

func (m *Machine) unjudgedRecord() *EndedWork {
	if e := &m.claim.EndedWork; e.Cause != "" && e.Generation == m.claim.Generation && !e.Died && !e.FromOutside && !e.Displaced {
		return e
	}
	return nil
}

func (m *Machine) leaveRecord(typed EndedWork) {
	typed.At, typed.Generation = m.deps.Clock.Now(), m.claim.Generation
	if held := &m.claim.EndedWork; held.Tells() {
		held.At, held.Died, held.FromOutside, held.Displaced, held.Outlived, held.Generation =
			typed.At, false, typed.FromOutside, typed.Displaced, false, typed.Generation
		return
	}
	typed.Told = true
	m.claim.EndedWork = typed
}

func (c Claim) recordedFromOutside() bool {
	return c.EndedWork.FromOutside && c.EndedWork.Generation == c.Generation
}

func (c Claim) recordedDisplaced() bool {
	return c.EndedWork.Displaced && c.EndedWork.Generation == c.Generation
}

func (c Claim) decidedFromOutside() bool {
	return c.DeathCharged && c.recordedFromOutside()
}

func (c Claim) chargedDeath() bool {
	return c.DeathCharged && !c.decidedFromOutside()
}

func (c Claim) judgedDeath() bool {
	return c.chargedDeath() || c.EndedWork.Died && c.EndedWork.Generation == c.Generation
}

const continuedFromOutsideLine = "supervise: the claim's pod ended from outside it; continued in its own session and charged nothing"

// ProcessEnd is what a replacement did to the claim's process (replaceProcess): the end the
// machine reached, which is not always the one it set out to make. It is read from the claim the
// replacement left rather than from its error, because the two answer different questions — the
// error says whether everything that end needed was written, and this says what became of the
// worker — and a caller that tells somebody about it needs the second (backstopStalledTurn,
// Deps.StallBackstopped). A process ended whose record the store then refused is ended all the
// same, and a replacement that stopped before it touched the process ended nothing at all.
//
// It is the daemon's whole classification of what became of a worker, so a state a replacement
// can leave a worker in is a value here and never a hole between two values: the owner's notice
// is written from this type alone, and three things are total over it rather than over the paths
// anyone remembered — the telling (TellsOwner), the sentence the notice carries (the daemon's
// stallBackstopEnds) and the case that drives each end (the walk in stallbackstop_test.go).
// Every value is listed in ProcessEnds, which those walks read.
type ProcessEnd string

const (
	// EndNotMade is the claim still holding the process the replacement found, and its turn with
	// it, with no launch queued: the take-back that replacement begins with was refused
	// (interrupted), or the take-back landed and the launch's own lifecycle recheck refused
	// (relaunchRefused). No process was let go and none is coming, so the next sweep posts over
	// the claim again, which is why it is the one end told to nobody (TellsOwner).
	EndNotMade ProcessEnd = "not made"
	// EndRelaunched is the process let go and stopped and the claim's session brought back on a
	// new one, which the claim records (launchTries).
	EndRelaunched ProcessEnd = "relaunched"
	// EndRelaunchParked is the turn's task taken back (interrupted) and the launch that replaces
	// the process parked by the wake pacing until its turn (reserveWake, waitOnMachine). The claim
	// still records the process and still runs it until that turn, which is where the launch
	// stops it and brings the session back (wakeNow, launchNow) — unless a suspension held
	// meanwhile ends the claim there instead (endHeld), the lifecycle recheck that turn makes
	// first refuses the launch and leaves the process as it is (runWake, relaunchRefused), or the
	// tree's close has dropped the wake with the process (letGo). It is an end of its own because
	// something has happened to this worker — the task it was serving is owed to it
	// again — while nothing has been relaunched yet, and the two sentences are not the same news.
	EndRelaunchParked ProcessEnd = "relaunch parked"
	// EndRelaunchWaitsForPod is the process let go and stopped and the launch that replaces it
	// waiting at its issue pod's gate behind the roles of the pod that start or load their
	// sessions before it, one load at a time (askPod, wake.park). It asks as no request's
	// (launch), so, where no request has led the pod's run of starts, a start asked after it can
	// go ahead of it (podQueue.next): one a request raised, or, where no such start waits, the
	// start of the role working the issue's current phase and, unless this launch is that role's,
	// one of a role before its own in claim.Roles. It may wait out more than one load. The claim
	// is written launching and records no process, and the gate's grant of its start starts the
	// replacement (podStartDue) — unless a suspension or a retirement of the claim takes the
	// launch out of the gate first (endPodPark), the start the grant makes is refused until the
	// claim's launch budget runs out (launchTries, fail), a project pause holds it at the grant
	// (pauseGate), or the daemon's stop leaves the launch
	// to its next boot. It is an end of its own because the claim alone reads as the relaunch
	// still to make (EndRelaunchPending), where nothing refused or cut this one short: it is
	// queued at the gate.
	EndRelaunchWaitsForPod ProcessEnd = "relaunch waits for its pod"
	// EndRelaunchPending is the process let go and stopped with nothing in its place: the
	// launch's own write was refused and the same launch waits on the probe interval
	// (relaunchLater), or the daemon's stop cut it short and the next boot makes it. The claim
	// records no process either way.
	EndRelaunchPending ProcessEnd = "relaunch pending"
	// EndSuspended is a suspension held for the turn ending the process rather than replacing it
	// (endHeld): nothing runs for the claim until it is resumed.
	EndSuspended ProcessEnd = "suspended"
	// EndFailed is every try at the replacement failing until the claim's launch budget is gone
	// (launchTries, fail): nothing runs for the claim and nothing relaunches it.
	EndFailed ProcessEnd = "failed"
)

// ProcessEnds is every value of ProcessEnd, in the order they are declared. A value added to the
// type is added here: TestProcessEndsListsEveryEndDeclared reads this package's own source and
// fails until it is, and the walk that keeps the owner's notice total over the type reads this
// list (the daemon's TestTheNoticeHasWordsForEveryEndThatTellsItsOwner). A fresh slice is returned
// so that no caller can edit the one the next reads.
func ProcessEnds() []ProcessEnd {
	return []ProcessEnd{EndNotMade, EndRelaunched, EndRelaunchParked, EndRelaunchWaitsForPod, EndRelaunchPending, EndSuspended, EndFailed}
}

// TellsOwner is whether this end is news for the claim's owner, which is the one thing the
// machine decides about the telling: the call that tells is a single one (backstopStalledTurn),
// so an end that tells is told once per decision that reaches it. A stall can be decided twice:
// a wake lives only in memory, so a daemon restart while a relaunch is parked forgets it, and
// the next sweep decides the claim again and tells again.
//
// Every end but EndNotMade is something that happened to the worker — a relaunch committed, its
// process stopped, its session brought back, its claim failed — and EndNotMade is the claim
// still holding its process with nothing queued to replace it, which telling of would send an
// architect looking for a recovery nobody made.
//
// It is written as "everything but" rather than as a list of the ends that tell, because the
// failure this rule exists against is silence: a value added to the type tells its owner before
// anyone remembers to enumerate it, and the worst it can then say is that the daemon has no
// sentence for what it did (the daemon's stallBackstopEnd), which is a notice somebody reads
// rather than a worker that stopped with nobody told.
func (e ProcessEnd) TellsOwner() bool { return e != EndNotMade }

func (m *Machine) replaceProcess(ctx context.Context, interruption string, outOfMemory bool, ending string) (ProcessEnd, error) {
	found := ""
	if loc := m.claim.Locator; loc != nil {
		found = loc.Incarnation
	}
	parked := m.wake
	m.stopUnconfirmed = false
	err := m.replaceNow(ctx, interruption, outOfMemory, ending)
	return m.endReached(found, parked), err
}

func (m *Machine) replaceNow(ctx context.Context, interruption string, outOfMemory bool, ending string) error {
	if err := m.interrupted(ctx, interruption, outOfMemory); err != nil {
		return err
	}
	if m.held != nil {
		return m.endHeld(ctx, false, stopOwed)
	}
	return m.launch(ctx, ending)
}

func (m *Machine) endReached(found string, parked *wake) ProcessEnd {
	if m.wake != nil && m.wake != parked {
		if m.wake.park != nil {
			return EndRelaunchWaitsForPod
		}
		return EndRelaunchParked
	}
	if loc := m.claim.Locator; loc != nil {
		if loc.Incarnation == found {
			return EndNotMade
		}
		return EndRelaunched
	}
	switch m.claim.State {
	case StateSuspended:
		return EndSuspended
	case StateFailed:
		return EndFailed
	}
	return EndRelaunchPending
}
