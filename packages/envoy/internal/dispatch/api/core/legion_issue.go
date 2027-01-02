package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type LegionIssueResponse struct {
	Issue                      string            `json:"issue"`
	Project                    string            `json:"project"`
	Configured                 bool              `json:"configured"`
	State                      *legionIssueState `json:"state"`
	Read                       *legionIssueRead  `json:"read"`
	RunsRevision               int64             `json:"runs_revision"`
	StartWait, StartHoldReason string            `json:"-" dispatch:"private"`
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
	_, err = legion.GetSettings(ctx, tx, answer.Project)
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
			blockers := current.Admission.BlockersOf(key)
			if answer.State != nil {
				blockers = answer.State.BlockedBy
			} else if blockers, err = legionBlockersSeen(ctx, tx, blockers); err != nil {
				return LegionIssueResponse{}, err
			}
			reason, err := seenHoldReason(ctx, tx, detail, current.Admission.HoldOf(key))
			if err != nil {
				return LegionIssueResponse{}, err
			}
			answer.StartWait, answer.StartHoldReason = childStartWait(&answer, current.Admission, len(blockers) != 0, reason)
		}
	}
	if err := store.AsOwnerIn(ctx, tx, store.OwnerCountsIssueRuns, func(owner store.Queryer) (err error) {
		answer.RunsRevision, err = workflowstore.IssueRunsRevision(ctx, owner, key)
		return err
	}); err != nil {
		return LegionIssueResponse{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return LegionIssueResponse{}, err
	}
	return answer, nil
}

func childStartWait(answer *LegionIssueResponse, admission *legion.Admission, blocked bool, reason string) (wait, holdReason string) {
	switch {
	case !answer.Configured:
		return "daemon_not_configured", ""
	case answer.Read != nil && !answer.Read.OK:
		return "daemon_unreachable", ""
	}
	var queued bool
	if answer.State != nil {
		queued = answer.State.WaitingLine != nil
	} else {
		_, _, queued = admission.Place(answer.Issue)
	}
	switch {
	case blocked:
		return "dependency", ""
	case queued:
		return "capacity", ""
	}
	switch {
	case reason == legion.HoldDesignGate:
		return "approval", reason
	case reason != "" || (answer.State != nil && answer.State.Phase == legion.PhaseHeld):
		return "held", reason
	default:
		return "awaiting_daemon", ""
	}
}

func seenHoldReason(ctx context.Context, q store.Queryer, issue *model.Issue, hold legion.HeldIssue) (string, error) {
	if !ViewerHidesRows(ctx) {
		return hold.Reason, nil
	}
	var told bool
	var keys, seen []string
	var err error
	hold.HeldBy = nil
	switch hold.Reason {
	case "label_off", "task_stopped", "close_waits", "at_work", "unclassified":
		told = true
	case "dispatch_blocker", "children_first", "awaiting_children":
		holders := openChildrenOf
		if len(hold.HeldBy) != 0 {
			holders = func(context.Context, store.Queryer, string) ([]string, error) { return hold.HeldBy, nil }
		} else if hold.Reason == "dispatch_blocker" {
			told = len(issue.UnmetBlockers) != 0
			break
		}
		_, seen, err = issuesAroundSeen(ctx, q, issue.Key, holders)
		told = len(seen) != 0
	case legion.HoldDesignGate, "tree_closed", "tree_parked", "ancestry", "root_awaiting_person":
		keys, seen, err = issuesAroundSeen(ctx, q, issue.Key, refs.IssueAncestors)
		told = len(seen) == len(keys)
	}
	if !told {
		return "", err
	}
	return hold.Reason, err
}

func issuesAroundSeen(ctx context.Context, q store.Queryer, key string, around func(context.Context, store.Queryer, string) ([]string, error)) (keys, seen []string, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) error {
		var err error
		if keys, err = around(ctx, owner, key); err != nil {
			return err
		}
		seen, err = SeenIssueKeys(ctx, owner, keys)
		return err
	})
	return keys, seen, err
}

func openChildrenOf(ctx context.Context, q store.Queryer, key string) (children []string, err error) {
	err = q.QueryRow(ctx, `select coalesce(array_agg(key), '{}') from issues where parent_key = $1 and status not in ('done', 'icebox')`, key).Scan(&children)
	return children, err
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

func legionBlockersSeen(ctx context.Context, q store.Queryer, blockers []string) (seen []string, err error) {
	if len(blockers) == 0 || !ViewerHidesRows(ctx) {
		return blockers, nil
	}
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(owner store.Queryer) (err error) {
		seen, err = SeenIssueKeys(ctx, owner, blockers)
		return err
	})
	return seen, err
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
