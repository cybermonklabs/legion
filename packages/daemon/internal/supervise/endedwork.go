package supervise

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type RoleFailureKind string

const (
	RoleFailedToStart  RoleFailureKind = "start"
	RoleDied           RoleFailureKind = "death"
	RoleExitedIdle     RoleFailureKind = "exit"
	RoleRetired        RoleFailureKind = "retired"
	RoleProviderFailed RoleFailureKind = "provider_error"
)

// RoleFailure is a failed or unproductive exit of a claim's agent, carried from the machine to the
// write that records it, which queues it for Dispatch's issue.role_failed record.
type RoleFailure struct {
	Claim   claim.Token     `json:"claim"`
	Role    claim.Role      `json:"role"`
	Kind    RoleFailureKind `json:"kind"`
	Cause   string          `json:"cause"`
	At      time.Time       `json:"at"`
	Session string          `json:"session"`
}

// ID names the failure once for its issue, which is how Dispatch drops a failure sent again.
func (f RoleFailure) ID() string {
	return fmt.Sprintf("%s:%s:%s", f.Claim, f.Kind, f.At.UTC().Format(time.RFC3339Nano))
}

func (m *Machine) recordFailure(kind RoleFailureKind, cause string, at time.Time) {
	m.failures = append(m.failures, RoleFailure{Claim: m.claim.Token, Role: m.claim.Role, Kind: kind, Cause: cause, At: at,
		Session: m.claim.Session})
}

func (m *Machine) confirmFailures(written []RoleFailure) {
	if len(written) == 0 || len(written) > len(m.failures) || !slices.Equal(written, m.failures[:len(written)]) {
		return
	}
	m.failures = slices.Clip(m.failures[len(written):])
	if len(m.failures) == 0 {
		m.failures = nil
	}
}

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
	FailedStarts               int                    `json:"failedStarts,omitempty"`
	StartFailure               string                 `json:"startFailure,omitempty"`
}

func (e EndedWork) Tells() bool { return (e.Cause != "" || e.FailedStarts > 0) && !e.Told }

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
	newer.FailedStarts, newer.StartFailure = e.FailedStarts, e.StartFailure
	return newer
}

func (e EndedWork) afterFailedStart(cause string, at time.Time, generation uint64) EndedWork {
	if !e.Tells() {
		e = EndedWork{At: at, Generation: generation, Reported: true}
	}
	e.FailedStarts++
	e.StartFailure = cause
	return e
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

const endEnded = "the daemon ended its session"

func keepsWakePlace(cause string) bool {
	return cause == endStopped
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
	kept := cause == endReviewTurn || ended.Death == runtime.DeathMissingCheckout || (ended.Death != "" && HoldsTask(m.claim.Pending))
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
