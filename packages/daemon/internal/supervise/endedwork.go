package supervise

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// EndedWork is the claim's record of what the last let-go of its process ended of the work its
// agent had running (dispatch://INFRA-3276 R3): when, why in the daemon's own words, whether a
// turn was cut off and whether that turn was the pending task's, what background work the
// process's own activity report named, whether the daemon held a report of that process that
// speaks of its last turn at all, and whether the record has been told. The next process is told
// it in a prompt: the sentence RelaunchSentence composes from it, in front of the task the claim
// holds or as a delivery of the daemon's own when it holds none (Delivery.message,
// queueRelaunch), and marked told at the confirmation of the prompt that carried it
// (confirmCarrying). This is the record that sentence is built from, written where the machine
// lets the process go (letGo, recordEnd) and persisted on the claim's row (store's ended_work),
// since that prompt can be a relaunch, a wake and a daemon restart away.
//
// A let-go that ended nothing worth telling — no turn running, no task taken back, no background
// work reported, and a report of the process's last turn or no turn run in it (recordEnd) —
// records nothing, so the zero value, Cause empty, is a claim whose let-gos ended nothing worth
// telling or that has been let go of none. This is the one list of the ends that ended nothing
// worth telling and still leave a record, with what each record tells:
//
//   - A death the runtime read a plain cause of (Death), of a claim holding a task: recordEnd
//     records it whatever it cut off, untold, so the role's next task says what killed the
//     process (dispatch://INFRA-1117 R9).
//   - An end from outside the pod (FromOutside, markFromOutside) and a displacement (Displaced,
//     markDisplaced, but not over an end already decided): each leaves a record of its launch's
//     end typed as its judgement, so every later report of the launch reads that judgement
//     (leaveRecord). The record is told already, by no delivery, so no prompt carries it and the
//     next process is told nothing of that end; but where an earlier launch's record still tells,
//     that record becomes this launch's, typed as this end's, and keeps its own words, which the
//     next process is told.
//   - The judgement of an end over a record of the launch that no judgement types (unjudgedRecord;
//     retype: died, markFromOutside, markDisplaced): the record takes the judgement's cause and
//     type and keeps its told state. It is the record of a death a verdict finding the process
//     running ended (Outlived), which that verdict left told by no delivery and holding no fact of
//     the death (reportedProcess), so the next process is told nothing of the end, exactly as it
//     would be had the false death never been; or one an earlier daemon stored without the types.
//
// Every other let-go that ended nothing worth telling leaves the record as it stood, and the next
// process is told nothing of that end.
type EndedWork struct {
	At                         time.Time              `json:"at"`
	Cause                      string                 `json:"cause"`
	Death                      runtime.DeathCauseKind `json:"death,omitempty"`
	FromOutside                bool                   `json:"fromOutside,omitempty"`
	Died                       bool                   `json:"died,omitempty"`
	Displaced                  bool                   `json:"displaced,omitempty"`
	Outlived                   bool                   `json:"outlived,omitempty"`
	SentAgain                  string                 `json:"sentAgain,omitempty"`
	TookBack                   string                 `json:"tookBack,omitempty"`
	TookBackEarlierTask        bool                   `json:"tookBackEarlierTask,omitempty"`
	TookBackEarlierOutOfMemory bool                   `json:"tookBackEarlierOutOfMemory,omitempty"`
	Earlier                    *EndedWork             `json:"earlier,omitempty"`
	Generation                 uint64                 `json:"generation"`
	Turn                       bool                   `json:"turn,omitempty"`
	TaskTurn                   bool                   `json:"taskTurn,omitempty"`
	Background                 bool                   `json:"background,omitempty"`
	Kinds                      []string               `json:"kinds,omitempty"`
	Reported                   bool                   `json:"reported"`
	Told                       bool                   `json:"told,omitempty"`
	ToldBy                     string                 `json:"toldBy,omitempty"`
}

// Tells is whether the next prompt to this claim's agent must still carry the record: a let-go
// recorded something and no turn has confirmed a prompt that carried it.
func (e EndedWork) Tells() bool { return e.Cause != "" && !e.Told }

func (e EndedWork) joined(newer EndedWork) EndedWork {
	newer.Turn = newer.Turn || e.Turn
	newer.TaskTurn = newer.TaskTurn || e.TaskTurn
	newer.Background = newer.Background || e.Background
	kinds := slices.Clone(e.Kinds)
	for _, kind := range newer.Kinds {
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	newer.Kinds = kinds
	newer.Reported = newer.Reported && e.Reported
	return newer
}

func (e EndedWork) clone() EndedWork {
	e.Kinds = slices.Clone(e.Kinds)
	if e.Earlier != nil {
		earlier := e.Earlier.clone()
		e.Earlier = &earlier
	}
	return e
}

func (e *EndedWork) retype(at time.Time, cause string, death runtime.DeathCauseKind) {
	e.At, e.Cause, e.Death, e.Outlived = at, cause, death, false
}

// ActivityReport is one launch's last activity report as the store holds it
// (PutClaimActivity's columns, the phase reminder aside): when the session read what it was
// doing, whether background work of its own was running, when that work was first reported
// running in the stretch of reports that have each said it runs since (BackgroundSince, zero
// where Background is false), and the kinds it named.
type ActivityReport struct {
	At              time.Time
	Background      bool
	BackgroundSince time.Time
	Kinds           []string
}

const (
	noEnd          = ""
	endRetired     = "the daemon retired it after its prompts came to nothing"
	endStalePlugin = "it ran an older plugin and was started again on the current one"
	endDisplaced   = "its pod was replaced"
	endFromOutside = "its pod was ended from outside it"
	endRepointed   = "its address changed"
	endStopped     = "its claim was stopped"
	endReviewHead  = "the head it reviews moved, and it was started again at the recorded head"
	endReviewTurn  = "its last turn ran while the pull request stood at a head other than the one it reads, and it was started again at the recorded head"
)

func endDied(observation runtime.Observation) string {
	account := strconv.Quote(deathAccount(observation))
	plain := plainCause(observation.Cause)
	if plain == "" {
		return "the process died: " + account
	}
	told := plain + ". "
	if note := diskNote(observation.Cause); note != "" {
		told += note + " "
	}
	return told + runtimeDetail + account
}

func endStalled(bound time.Duration, inTurn bool) string {
	if inTurn {
		return stalledTurnCause + bound.String()
	}
	return stalledClaimCause + bound.String()
}

func endedPastBound(bound time.Duration) string {
	return pastBoundCause + bound.String() + ", so the daemon ended it"
}

const (
	stalledTurnCause  = "its turn showed no progress for "
	stalledClaimCause = "its claim showed no progress for "
	pastBoundCause    = "its turn stayed open longer than "
)

func endSuspended(by SuspendSource) string { return fmt.Sprintf("it was suspended (%s)", by) }

var (
	endSuspendedByController = endSuspended(SuspendedByController)
	endSuspendedByOperator   = endSuspended(SuspendedByOperator)
)

func keepsWakePlace(cause string) bool {
	return cause == endStopped || cause == endSuspendedByController || cause == endSuspendedByOperator
}

func stopsFirst(cause string) bool {
	switch cause {
	case endStalePlugin, endRepointed, endReviewHead, endReviewTurn:
		return true
	}
	return strings.HasPrefix(cause, stalledTurnCause) || strings.HasPrefix(cause, stalledClaimCause) ||
		strings.HasPrefix(cause, pastBoundCause)
}

func endFailed(why string) string { return "its claim failed: " + strconv.Quote(why) }

func endNeverReady(never string) string { return "its agent " + never + ", so the daemon retired it" }

func (m *Machine) recordEnd(ctx context.Context, cause string, death runtime.DeathCauseKind, fromOutside, displaced, died bool) bool {
	m.untellInFlight()
	if m.claim.Locator == nil {
		return false
	}
	if held := m.claim.EndedWork; held.Cause != "" && held.Generation == m.claim.Generation && !held.Outlived && held.Background {
		return true
	}
	if cause == noEnd || m.claim.DeathCharged || (m.claim.EndedWork.Cause != "" &&
		m.claim.EndedWork.Generation == m.claim.Generation && !m.claim.EndedWork.Outlived) {
		report, held := m.launchActivity(ctx)
		return !held || report.Background || report.At.Before(m.claim.LastTurnStart)
	}
	state := m.endState()
	ended := EndedWork{Cause: cause, Death: death, FromOutside: fromOutside, Displaced: displaced, Died: died,
		Generation: m.claim.Generation, Turn: state == StateWorking}
	if p := m.claim.Pending; p != nil {
		taken := m.cutTurnOf != "" && p.ID == m.cutTurnOf
		ended.TaskTurn = taken || (ended.Turn && !p.ConfirmedAt.IsZero())
	}
	ranTurn := state == StateWorking || state == StateIdle
	report, reported := m.launchActivity(ctx)
	mayHaveLostBackground := !reported || report.Background || report.At.Before(m.claim.LastTurnStart)
	if reported && report.Background {
		ended.Background, ended.Kinds = true, slices.Clone(report.Kinds)
	}
	ended.Reported = reported && !(ranTurn && report.At.Before(m.claim.LastTurnStart))
	kept := cause == endReviewTurn || (ended.Death != "" && HoldsTask(m.claim.Pending))
	if !kept && !ended.Turn && !ended.TaskTurn && !ended.Background && (ended.Reported || !ranTurn) {
		return mayHaveLostBackground
	}
	ended.At = m.deps.Clock.Now()
	m.log.Warn("supervise: the relaunch ended work the agent had running",
		"cause", cause, "generation", ended.Generation, "turn", ended.Turn, "taskTurn", ended.TaskTurn,
		"background", ended.Background, "kinds", ended.Kinds, "reported", ended.Reported,
		"delivery", pendingID(m.claim.Pending))
	held := m.claim.EndedWork
	if held.Tells() {
		ended = held.joined(ended)
	}
	if died && held.Cause != "" && held.Generation != m.claim.Generation {
		held.Earlier = nil
		ended.Earlier = &held
	}
	ended.SentAgain = m.claim.EndedWork.SentAgain
	m.claim.EndedWork, m.carried.ended = ended, false
	return mayHaveLostBackground
}

func (m *Machine) recordGoneEnd(ctx context.Context, cause string, death runtime.DeathCauseKind, fromOutside, displaced, died bool) {
	if p := m.claim.Pending; p != nil && !p.ConfirmedAt.IsZero() {
		m.cutTurnOf = p.ID
	}
	m.recordEnd(ctx, cause, death, fromOutside, displaced, died)
}

func (m *Machine) endState() ClaimState {
	if m.claim.State != StateWorking {
		return m.claim.State
	}
	if m.heldStopBack != "" {
		return m.heldStopBack
	}
	run := m.compacting
	if run == nil {
		run = m.lostCompaction
	}
	if run != nil && !run.inTurn {
		return run.back
	}
	return StateWorking
}

func (m *Machine) launchActivity(ctx context.Context) (ActivityReport, bool) {
	if m.deps.ClaimActivity == nil {
		return ActivityReport{}, false
	}
	reading, cancel := m.bounded(ctx)
	defer cancel()
	report, held, err := m.deps.ClaimActivity(reading, m.claim.Token, m.claim.Generation)
	if err != nil {
		m.log.Warn("supervise: the activity report of the process being let go could not be read; its end records no report",
			"generation", m.claim.Generation, "error", err)
		return ActivityReport{}, false
	}
	return report, held
}
