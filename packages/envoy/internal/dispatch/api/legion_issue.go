// legion_issue.go serves GET /api/v1/issues/{key}/legion, and the legion member GET
// /api/v2/issues/{key} answers with include=legion, one issue's Legion state from what the Legion
// intake recorded (dispatch://INFRA-4869): whether the issue's project names a daemon, the issue's
// phase, the claims of its roles, its slot, its place in the daemon's waiting line, what holds it
// and what it waits on from a person, the newest read of the project's daemon, and the revision of
// the issue's runs. readLegionIssue computes that body from the key alone, so the `legion_issue`
// live view of the issue answers through the same function and sends the GET body byte for byte,
// the hub's rule for every kind (live_frames.go), and the /api/v2 member is that body too, its
// runs' revision the one the live view carries.
//
// Like the board (legion_board.go) it reads what Dispatch holds and never calls the daemon, and it
// reads an issue's observations through the board's own per-issue rule (legion.IssueState), so a
// card and this answer agree on the phase, the roles in a turn and the slot (the spec's R1).
// Unlike the board it refuses no project: the daemons of other projects write runs to this
// Dispatch too, and an issue's runs are its own whatever daemon its project names, so a project
// that names none answers `configured` false, with no state and no read, and still the runs'
// revision, rather than the board's LEGION_NOT_CONFIGURED (the plan's decisions 1 and 2).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type legionIssueResponse struct {
	Issue                      string            `json:"issue"`
	Project                    string            `json:"project"`
	Configured                 bool              `json:"configured"`
	State                      *legionIssueState `json:"state"`
	Read                       *legionIssueRead  `json:"read"`
	RunsRevision               int64             `json:"runs_revision"`
	startWait, startHoldReason string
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

func (s *server) getLegionIssue(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	answer, err := s.readLegionIssue(r.Context(), r.PathValue("key"), nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// readLegionIssue reads the project, settings, daemon read, issue state and runs'
// revision in one read-only, repeatable-read store.Pool.Snapshot. This keeps
// configured, state and the daemon read consistent with the same database view.
func (s *server) readLegionIssue(ctx context.Context, key string, detail *model.Issue) (legionIssueResponse, error) {
	tx, err := s.deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return legionIssueResponse{}, err
	}
	defer tx.Rollback(ctx)
	if _, carried := viewerFrom(ctx); carried {
		if ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {
			return legionIssueResponse{}, err
		}
	}
	answer := legionIssueResponse{Issue: key}
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&answer.Project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return legionIssueResponse{}, errorf(apicode.NotFound, "not found")
		}
		return legionIssueResponse{}, err
	}
	var current legion.IssueCurrent
	_, err = legion.GetSettings(ctx, tx, answer.Project)
	switch {
	case errors.Is(err, legion.ErrNoSettings):
	case err != nil:
		return legionIssueResponse{}, err
	default:
		answer.Configured = true
		read, err := readDaemonRead(ctx, tx, answer.Project)
		if err != nil {
			return legionIssueResponse{}, err
		}
		if read != nil {
			answer.Read = &legionIssueRead{At: read.at.UTC(), OK: read.ok, Error: read.failure}
		}
		current, err = legion.ReadIssue(ctx, tx, answer.Project, key)
		if err != nil {
			return legionIssueResponse{}, err
		}
		answer.State = legionIssueStateOf(key, current)
		var line []string
		if current.Admission != nil {
			line = current.Admission.Waiting
		}
		if err := holdLegionIssueToSight(ctx, tx, key, line, answer.State); err != nil {
			return legionIssueResponse{}, err
		}
	}
	if detail != nil && detail.Status == "todo" && detail.Parent != nil && s.deps.ParentStatusRule.holds(answer.Project) &&
		(!current.Recorded || current.State.Phase == legion.PhaseUnrecorded || current.State.Phase == legion.PhaseHeld ||
			(current.State.Phase == legion.PhaseAdmitted && current.State.Slot == nil)) {
		var managed bool
		err := tx.QueryRow(ctx, legionManagedStatusOfRowSQL, detail.Parent, detail.Labels, detail.Project).Scan(&managed)
		if err != nil {
			return legionIssueResponse{}, err
		}
		if managed {
			answer.startWait, answer.startHoldReason = childStartWait(&answer, current.Admission)
		}
	}
	if answer.RunsRevision, err = workflowstore.IssueRunsRevision(ctx, tx, key); err != nil {
		return legionIssueResponse{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return legionIssueResponse{}, err
	}
	return answer, nil
}

const childStartWaitText = " For a Todo child in a listed Legion tree, include=legion also returns start_wait " +
	"alongside the issue's status. It names what keeps the child from starting, " +
	"even if the child or parent has no daemon record: daemon_not_configured, daemon_unreachable, dependency, " +
	"capacity (in the daemon's waiting line), approval (the design gate is closed), held, or awaiting_daemon " +
	"(no start or wait reported yet). start_hold_reason gives the daemon's reason when it reported a hold."

func childStartWait(answer *legionIssueResponse, admission *legion.Admission) (wait, holdReason string) {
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
	if state == nil || !viewerHidesRows(ctx) {
		return nil
	}
	seen, err := seenIssueKeys(ctx, q, state.BlockedBy)
	if err != nil {
		return err
	}
	state.BlockedBy, state.Needs = seen, seen
	if state.WaitingLine != nil {
		line, err := seenIssueKeys(ctx, q, waiting)
		if err != nil {
			return err
		}
		state.WaitingLine = nil
		if place := slices.Index(line, key); place >= 0 {
			state.WaitingLine = &legionIssueWaitingLine{Place: place + 1, Length: len(line)}
		}
	}
	if state.WaitingOn != nil && state.WaitingOn.Ask != "" {
		sees, err := askSeen(ctx, q, state.WaitingOn.Ask)
		if err != nil {
			return err
		}
		if !sees {
			state.WaitingOn = nil
		}
	}
	return nil
}

func legionIssueWaitOf(key string, stored json.RawMessage) *legionIssueWaitingOn {
	if stored == nil {
		return nil
	}
	var daemon struct {
		Kind        string     `json:"kind"`
		Ask         string     `json:"ask"`
		ArtifactID  string     `json:"artifactId"`
		GateVersion *int       `json:"gateVersion"`
		Since       *time.Time `json:"since"`
		AnsweredAt  *time.Time `json:"answeredAt"`
		AnsweredBy  string     `json:"answeredBy"`
	}
	reason := "does not decode"
	if err := json.Unmarshal(stored, &daemon); err == nil {
		if daemon.Kind != "" {
			wait := legionIssueWaitingOn(daemon)
			return &wait
		}
		reason = "names no kind"
	}
	slog.Warn("dispatch: an issue's Legion read answers waiting_on null for a stored waitingOn it cannot read",
		"issue", key, "reason", reason)
	return nil
}
