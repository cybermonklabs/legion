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
	queued, custody := m.queueEndedTaskClaim(ctx)
	if queued {
		return custody
	}
	if ended, err := m.endWhileChildrenWait(ctx); ended {
		return errors.Join(custody, err)
	}
	written := m.persist(ctx)
	_, err := m.replaceProcess(ctx, displacedMidTurn, observation.OutOfMemory, endDisplaced)
	return errors.Join(custody, written, err)
}

// queueEndedTaskClaim queues an exact task claim whose process ended with its pod, as a task process that
// died is queued (taskProcessDied), charging nothing. The task roster starts a task process again, not this
// machine (launchGated), so a claim left as it was would read as running in a pod that is gone: no pod update
// of its issue would open again, and an unreported task would never be started again. A failed read of the
// claim's task custody queues nothing: the claim takes the ordinary path, whose launch gate reads it again.
func (m *Machine) queueEndedTaskClaim(ctx context.Context) (bool, error) {
	if m.deps.TaskClaim == nil {
		return false, nil
	}
	exact, err := m.deps.TaskClaim(ctx, m.claim.Token)
	if err != nil || !exact {
		return false, err
	}
	m.finishTaskProcessEnd()
	return true, m.queueEndedTaskProcess(ctx)
}

func (m *Machine) recordDisplaced(ctx context.Context, observation runtime.Observation, cause string, fromOutside bool) {
	incarnation, process := noProcessRecorded, noProcessRecorded
	if loc := m.claim.Locator; loc != nil {
		incarnation, process = loc.Incarnation, loc.Label()
	}
	m.log.Warn("supervise: the process was displaced through no fault of its own, its pod replaced by the daemon, its pod ended by something outside it, or it another runtime's process this daemon takes over",
		"incarnation", incarnation, "process", process, "observed", string(observation.Kind),
		"podEndReading", string(observation.EndReading), "detail", observation.Detail, "cause", cause)
	m.processEnded(cause)
	m.recordGoneEnd(ctx, cause, "", fromOutside, !fromOutside, false)
}

const displacedMidTurn = "the process was displaced mid-turn, its pod replaced by the daemon, its pod ended by something outside it, or it another runtime's process this daemon takes over"

const noProcessRecorded = "no process the claim records"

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
	decided, starting := m.claim.decidedFromOutside(), slices.Contains(unready, m.claim.State)
	m.recordDisplaced(ctx, observation, endFromOutside, true)
	if err := m.interrupted(ctx, displacedMidTurn, observation.OutOfMemory); err != nil {
		return err
	}
	queued, custody := m.queueEndedTaskClaim(ctx)
	if queued {
		return custody
	}
	if ended, err := m.endWhileChildrenWait(ctx); ended {
		return errors.Join(custody, err)
	}
	m.log.Info(continuedFromOutsideLine, "starting", starting, "detail", observation.Detail)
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
	return errors.Join(custody, written, err)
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

type ProcessEnd string

const (
	EndNotMade             ProcessEnd = "not made"
	EndRelaunched          ProcessEnd = "relaunched"
	EndRelaunchParked      ProcessEnd = "relaunch parked"
	EndRelaunchWaitsForPod ProcessEnd = "relaunch waits for its pod"
	EndRelaunchPending     ProcessEnd = "relaunch pending"
	EndFailed              ProcessEnd = "failed"
)

func ProcessEnds() []ProcessEnd {
	return []ProcessEnd{EndNotMade, EndRelaunched, EndRelaunchParked, EndRelaunchWaitsForPod, EndRelaunchPending, EndFailed}
}

func (e ProcessEnd) TellsOwner() bool { return e != EndNotMade }

func (m *Machine) replaceProcess(ctx context.Context, interruption string, outOfMemory bool, ending string) (ProcessEnd, error) {
	return m.replaceProcessBy(ctx, interruption, outOfMemory, ending, m.launch)
}

// replaceProcessBy replaces the claim's process as replaceProcess does, and makes the new launch with launch.
func (m *Machine) replaceProcessBy(ctx context.Context, interruption string, outOfMemory bool, ending string,
	launch func(context.Context, string) error) (ProcessEnd, error) {
	found := ""
	if loc := m.claim.Locator; loc != nil {
		found = loc.Incarnation
	}
	parked := m.wake
	m.stopUnconfirmed = false
	err := m.replaceNow(ctx, interruption, outOfMemory, ending, launch)
	return m.endReached(found, parked), err
}

func (m *Machine) replaceNow(ctx context.Context, interruption string, outOfMemory bool, ending string, launch func(context.Context, string) error) error {
	if _, holds := m.pauseHolds(); holds && m.claim.Locator != nil && !m.processGone && m.claim.ProcessEndedAt().IsZero() {
		return launch(ctx, ending)
	}
	if err := m.interrupted(ctx, interruption, outOfMemory); err != nil {
		return err
	}
	return launch(ctx, ending)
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
	if IsGone(m.claim.State) {
		return EndFailed
	}
	return EndRelaunchPending
}
