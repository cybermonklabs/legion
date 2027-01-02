package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type LegionIssueResponse struct {
	Issue                      string                    `json:"issue"`
	Project                    string                    `json:"project"`
	Configured                 bool                      `json:"configured"`
	State                      *legionIssueState         `json:"state"`
	Read                       *legionIssueRead          `json:"read"`
	RunsRevision               int64                     `json:"runs_revision"`
	RetainedWaits              *[]legion.RetainedWait    `json:"retained_waits,omitempty" nullable:"false"`
	TaskLaunchClaims           *[]legion.TaskLaunchClaim `json:"task_launch_claims,omitempty" nullable:"false"`
	StartWait, StartHoldReason string                    `json:"-" dispatch:"private"`
}

type legionIssueState struct {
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

type legionIssueRead struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Error *string   `json:"error"`
}

// ReadLegionIssue reads the Legion state of an issue from content, as ReadLegionBoard does. Its runs_revision counts as the tables' owner
// on every pool, because a route and a live view have to give one reader the same number.
func (s *Server) ReadLegionIssue(ctx context.Context, content *store.Pool, key string, detail *model.Issue) (LegionIssueResponse, error) {
	tx, err := content.Snapshot(ctx)
	if err != nil {
		return LegionIssueResponse{}, err
	}
	defer tx.Rollback(ctx)
	if _, carried := ViewerFrom(ctx); carried {
		if ctx, _, err = SnapshotViewerOf(ctx, tx); err != nil {
			return LegionIssueResponse{}, err
		}
	}
	answer := LegionIssueResponse{Issue: key}
	if answer.Project, err = issues.ProjectOf(ctx, tx, key); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LegionIssueResponse{}, Errorf(apicode.NotFound, "not found")
		}
		return LegionIssueResponse{}, err
	}
	var current legion.IssueCurrent
	setting, err := legion.GetSettings(ctx, tx, answer.Project)
	switch {
	case errors.Is(err, legion.ErrNoSettings):
	case err != nil:
		return LegionIssueResponse{}, err
	default:
		answer.Configured = true
		misses, err := CallerMissesProject(ctx, tx)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		viewer, _ := ViewerFrom(ctx)
		read, err := readDaemonRead(ctx, tx, answer.Project, viewer, misses)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		if read != nil {
			answer.Read = &legionIssueRead{At: read.at.UTC(), OK: read.ok, Error: read.failure}
		}
		current, err = legion.ReadIssue(ctx, tx, answer.Project, key)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		answer.State = legionIssueStateOf(key, current)
		var line []string
		if current.Admission != nil {
			line = current.Admission.Waiting
		}
		if err := holdLegionIssueToSight(ctx, tx, key, line, answer.State); err != nil {
			return LegionIssueResponse{}, err
		}
	}
	if detail != nil && detail.Status == "todo" && detail.Parent != nil && s.Deps.ParentStatusRule.Holds(answer.Project) &&
		(!current.Recorded || current.State.Phase == legion.PhaseUnrecorded || current.State.Phase == legion.PhaseHeld ||
			(current.State.Phase == legion.PhaseAdmitted && current.State.Slot == nil)) {
		var managed bool
		err := tx.QueryRow(ctx, LegionManagedStatusOfRowSQL, detail.Parent, detail.Labels, detail.Project).Scan(&managed)
		if err != nil {
			return LegionIssueResponse{}, err
		}
		if managed {
			answer.StartWait, answer.StartHoldReason = childStartWait(&answer, current.Admission)
		}
	}
	if err := store.AsOwnerIn(ctx, tx, store.OwnerCountsIssueRuns, func(owner store.Queryer) (err error) {
		answer.RunsRevision, err = workflowstore.IssueRunsRevision(ctx, owner, key)
		return err
	}); err != nil {
		return LegionIssueResponse{}, err
	}
	if answer.Configured && detail != nil {
		reading, cancel := context.WithTimeout(ctx, 2*time.Second)
		retained, err := s.Deps.LegionStateReaders.RetainedWaits(reading, setting, key)
		cancel()
		if err == nil {
			waits := retained.Waits
			reasons := make([]*string, len(waits))
			for i := range waits {
				reasons[i] = &waits[i].WaitingOn
			}
			if err := HoldWaitReasonsToSight(ctx, tx, reasons); err != nil {
				return LegionIssueResponse{}, err
			}
			answer.RetainedWaits = &waits
			answer.TaskLaunchClaims = retained.TaskLaunchClaims
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return LegionIssueResponse{}, err
	}
	return answer, nil
}

// WaitReasonWithheld stands in place of a wait's reason that names an issue its reader may not see.
const WaitReasonWithheld = report.WaitReasonWithheld

// HoldWaitReasonsToSight replaces each of reasons that names an issue the request's viewer may not see with
// WaitReasonWithheld, and leaves every other reason whole. The wait that holds a reason stays in the answer.
func HoldWaitReasonsToSight(ctx context.Context, q store.Queryer, reasons []*string) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	return holdWaitReasons(ctx, q, reasons, func(owner store.Queryer, keys []string) (map[string]bool, error) {
		return HiddenIssueKeys(ctx, owner, keys)
	})
}

// HoldWaitReasonsTo is HoldWaitReasonsToSight of viewer in place of the request's viewer, for a reason that its
// reader passes on to readers who may see less than it does.
func HoldWaitReasonsTo(ctx context.Context, q store.Queryer, viewer model.Viewer, reasons []*string) error {
	return holdWaitReasons(ctx, q, reasons, func(owner store.Queryer, keys []string) (map[string]bool, error) {
		return sightkit.HiddenIssueKeysOf(ctx, owner, viewer, keys)
	})
}

func holdWaitReasons(ctx context.Context, q store.Queryer, reasons []*string, hiddenOf func(store.Queryer, []string) (map[string]bool, error)) error {
	var keys []string
	for _, reason := range reasons {
		keys = append(keys, IssueKeyInText.FindAllString(*reason, -1)...)
	}
	if len(keys) == 0 {
		return nil
	}
	var hidden map[string]bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) (err error) {
		hidden, err = hiddenOf(owner, keys)
		return err
	}); err != nil {
		return err
	}
	for _, reason := range reasons {
		if slices.ContainsFunc(IssueKeyInText.FindAllString(*reason, -1), func(key string) bool { return hidden[key] }) {
			*reason = WaitReasonWithheld
		}
	}
	return nil
}

func childStartWait(answer *LegionIssueResponse, admission *legion.Admission) (wait, holdReason string) {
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

func legionIssueStateOf(key string, current legion.IssueCurrent) *legionIssueState {
	if !current.Recorded {
		return nil
	}
	state := &legionIssueState{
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

func holdLegionIssueToSight(ctx context.Context, q store.Queryer, key string, waiting []string, state *legionIssueState) error {
	if state == nil || !ViewerHidesRows(ctx) {
		return nil
	}
	var blockers, line []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) (err error) {
		if blockers, err = SeenIssueKeys(ctx, owner, state.BlockedBy); err != nil || state.WaitingLine == nil {
			return err
		}
		line, err = SeenIssueKeys(ctx, owner, waiting)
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
		viewer, _ := ViewerFrom(ctx)
		wait := &legion.WaitDetail{Ask: state.WaitingOn.Ask, ArtifactID: state.WaitingOn.ArtifactID}
		waitSeen, err := LegionWaitsSeen(ctx, q, viewer, []*legion.WaitDetail{wait})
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
