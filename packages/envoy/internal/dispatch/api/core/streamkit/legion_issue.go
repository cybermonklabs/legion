package streamkit

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type LegionIssueResponse struct {
	Issue                      string            `json:"issue"`
	Project                    string            `json:"project"`
	Configured                 bool              `json:"configured"`
	State                      *LegionIssueState `json:"state"`
	Read                       *LegionIssueRead  `json:"read"`
	RunsRevision               int64             `json:"runs_revision"`
	StartWait, StartHoldReason string            `json:"-" dispatch:"private"`
}

type LegionIssueState struct {
	Phase          string                  `json:"phase"`
	PhaseSince     time.Time               `json:"phase_since"`
	PhaseStartSeen bool                    `json:"phase_start_seen"`
	Roles          []legion.RoleClaim      `json:"roles"`
	Slot           *int                    `json:"slot"`
	WaitingLine    *legionIssueWaitingLine `json:"waiting_line"`
	BlockedBy      []string                `json:"blocked_by"`
	Needs          []string                `json:"needs"`
	WaitingOn      *legionIssueWaitingOn   `json:"waiting_on"`
}

type legionIssueWaitingLine struct {
	Place  int `json:"place"`
	Length int `json:"length"`
}

type legionIssueWaitingOn struct {
	Kind        string     `json:"kind"`
	Ask         string     `json:"ask,omitempty"`
	ArtifactID  string     `json:"artifact_id,omitempty"`
	GateVersion *int       `json:"gate_version,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	AnsweredAt  *time.Time `json:"answered_at,omitempty"`
	AnsweredBy  string     `json:"answered_by,omitempty"`
}

type LegionIssueRead struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Error *string   `json:"error"`
}

func ChildStartWait(answer *LegionIssueResponse, admission *legion.Admission) (wait, holdReason string) {
	switch {
	case !answer.Configured:
		return "daemon_not_configured", ""
	case answer.Read != nil && !answer.Read.OK:
		return "daemon_unreachable", ""
	}
	var blocked, queued bool
	if answer.State != nil {
		blocked = len(answer.State.BlockedBy) != 0
		queued = answer.State.WaitingLine != nil
	} else {
		blocked = len(admission.BlockersOf(answer.Issue)) != 0
		_, _, queued = admission.Place(answer.Issue)
	}
	switch {
	case blocked:
		return "dependency", ""
	case queued:
		return "capacity", ""
	}
	reason := admission.HoldReasonOf(answer.Issue)
	switch {
	case reason == legion.HoldDesignGate:
		return "approval", reason
	case reason != "" || (answer.State != nil && answer.State.Phase == legion.PhaseHeld):
		return "held", reason
	default:
		return "awaiting_daemon", ""
	}
}

func LegionIssueStateOf(key string, current legion.IssueCurrent) *LegionIssueState {
	if !current.Recorded {
		return nil
	}
	state := &LegionIssueState{
		Phase: current.State.Phase, PhaseSince: current.State.PhaseSince.UTC(), PhaseStartSeen: current.PhaseStartSeen,
		Roles: current.State.Roles(), Slot: current.State.Slot,
		BlockedBy: current.Admission.BlockersOf(key), WaitingOn: legionIssueWaitOf(key, current.State.WaitingOn),
	}
	state.Needs = state.BlockedBy
	if place, length, ok := current.Admission.Place(key); ok {
		state.WaitingLine = &legionIssueWaitingLine{Place: place, Length: length}
	}
	return state
}

func HoldLegionIssueToSight(ctx context.Context, q store.Queryer, key string, waiting []string, state *LegionIssueState) error {
	if state == nil || !sightkit.ViewerHidesRows(ctx) {
		return nil
	}
	var blockers, line []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) (err error) {
		if blockers, err = sightkit.SeenIssueKeys(ctx, owner, state.BlockedBy); err != nil || state.WaitingLine == nil {
			return err
		}
		line, err = sightkit.SeenIssueKeys(ctx, owner, waiting)
		return err
	}); err != nil {
		return err
	}
	state.BlockedBy, state.Needs = blockers, blockers
	if state.WaitingLine != nil {
		state.WaitingLine = nil
		if place := slices.Index(line, key); place >= 0 {
			state.WaitingLine = &legionIssueWaitingLine{Place: place + 1, Length: len(line)}
		}
	}
	if state.WaitingOn != nil {
		viewer, _ := sightkit.ViewerFrom(ctx)
		wait := &legion.WaitDetail{Ask: state.WaitingOn.Ask, ArtifactID: state.WaitingOn.ArtifactID}
		waitSeen, err := sightkit.LegionWaitsSeen(ctx, q, viewer, []*legion.WaitDetail{wait})
		if err != nil {
			return err
		}
		if !waitSeen(wait) {
			state.WaitingOn = nil
		}
	}
	return nil
}

func legionIssueWaitOf(key string, stored json.RawMessage) *legionIssueWaitingOn {
	wait := DaemonWaitOf(key, stored)
	if wait == nil {
		return nil
	}
	return &legionIssueWaitingOn{Kind: wait.Kind, Ask: wait.Ask, ArtifactID: wait.ArtifactID,
		GateVersion: wait.GateVersion, Since: wait.Since, AnsweredAt: wait.AnsweredAt, AnsweredBy: wait.AnsweredBy}
}

func DaemonWaitOf(key string, stored json.RawMessage) *legion.WaitDetail {
	if stored == nil {
		return nil
	}
	var daemon legion.WaitDetail
	reason := "does not decode"
	if err := json.Unmarshal(stored, &daemon); err == nil {
		if daemon.Kind != "" {
			return &daemon
		}
		reason = "names no kind"
	}
	slog.Warn("dispatch: an issue's Legion read answers waiting_on null for a stored waitingOn it cannot read",
		"issue", key, "reason", reason)
	return nil
}
