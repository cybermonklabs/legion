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

// legionIssueResponse is GET /api/v1/issues/{key}/legion, and the legion member of GET
// /api/v2/issues/{key} (include=legion): the issue, the project its row names, whether that
// project names a Legion daemon, the issue's state as that daemon recorded it, the newest read of
// the daemon, and the revision of the issue's runs.
// The contracts package generates LegionIssueResponse from this Go type
// (packages/contracts/scripts/gen-api.ts).
type legionIssueResponse struct {
	Issue string `json:"issue"`
	// Project is the issue row's project_key: the project whose daemon the state and the read are
	// of. No route moves an issue to another project.
	Project string `json:"project"`
	// Configured is whether the project names a daemon, a legion_settings row. Where it is false
	// State and Read are null whatever rows an earlier daemon left in legion_current,
	// legion_observations and legion_reads: DELETE /api/v1/projects/{key}/legion/daemon and
	// DELETE /api/v2/projects/{key}/legion/daemon leave them (legion.DeleteSettings), and they are
	// no daemon's state now.
	Configured bool `json:"configured"`
	// State is null where the daemon does not record the issue: it has no `phase` row, or its
	// newest `phase` row is `null`, which covers every issue of a project whose daemon no read has
	// answered. The answer is a 200 with a null state and not a 404, so the live view answers that
	// case and then moves when the daemon records the issue, and a page tells an issue the daemon
	// does not hold from a read that failed.
	State *legionIssueState `json:"state"`
	// Read is the newest read of the project's daemon as the board's header takes it
	// (readDaemonRead), null where no read of that daemon was ever recorded, and always null
	// where Configured is false.
	Read *legionIssueRead `json:"read"`
	// RunsRevision is the count of the tuples of the issue's runs (workflowstore.IssueRunsRevision),
	// 0 for an issue Legion never ran, whatever Configured says: each write of a run that stores
	// something new raises it, while a write sent again, which stores nothing, leaves it, and that
	// rise is how an open page learns of a run, since a run's write appends no event. It is in the
	// GET body as well as the live one, so the two are one body.
	RunsRevision               int64 `json:"runs_revision"`
	startWait, startHoldReason string
}

// legionIssueState is the state of an issue the daemon records, each value read through the one
// per-issue rule the board's cards read (legion.IssueState) and the project's admission block
// (legion.Admission's Place and BlockersOf).
type legionIssueState struct {
	// Phase is the newest phase the daemon reported, and PhaseSince when Dispatch stored it.
	// PhaseStartSeen is whether Dispatch saw the issue enter that phase
	// (legion.IssueCurrent.PhaseStartSeen): where it is false the phase is the first value
	// Dispatch stored for the issue, so PhaseSince is when Dispatch first saw the issue there,
	// not when the phase began.
	Phase          string    `json:"phase"`
	PhaseSince     time.Time `json:"phase_since"`
	PhaseStartSeen bool      `json:"phase_start_seen"`
	// Roles is every role with a claim on the issue and the claim's state, a `retired` claim and a
	// role Dispatch does not know included: the roles legionclaim.Roles names first, in that
	// order, then the others by name (legion.IssueState.Roles). It is [] where no role has a claim.
	Roles []legion.RoleClaim `json:"roles"`
	// Slot is the index of the admission slot the issue holds, null while it holds none.
	Slot *int `json:"slot"`
	// WaitingLine is where the issue stands in the daemon's waiting line, null where that line does
	// not name it, and for a project whose daemon recorded no admission block.
	WaitingLine *legionIssueWaitingLine `json:"waiting_line"`
	// BlockedBy is the issues the admission block names as holding this one, in the order the
	// daemon stored them, and [] where it names none: never null, so a page reads the list and
	// needs no second rule for its absence.
	BlockedBy []string `json:"blocked_by"`
	Needs     []string `json:"needs"`
	// WaitingOn is what the issue waits on from a person, the daemon's stored waitingOn under the
	// API's names (legionIssueWaitOf), null where it waits on nothing and where that object does
	// not decode or names no kind.
	WaitingOn *legionIssueWaitingOn `json:"waiting_on"`
}

// legionIssueWaitingLine is where an issue stands in the daemon's waiting line: Place counts from
// 1 for the first in the line, and Length is the line's length (legion.Admission.Place).
type legionIssueWaitingLine struct {
	Place  int `json:"place"`
	Length int `json:"length"`
}

// legionIssueWaitingOn is what a root in `awaiting_person` waits on from a person: the daemon's
// waitingOn (packages/daemon/internal/api/state.go's WaitingOnView) under the API's names. Kind is
// `ask`, with Ask, the id of the oldest question of the issue's tree still with a person; or
// `gate`, with ArtifactID and GateVersion, a document of the issue and its version no person has
// reviewed; or a kind a later daemon names. Since is when the wait began, AnsweredAt when it was
// answered, and AnsweredBy how, not always by a person. Each member but Kind is absent
// where the daemon wrote none. A member the daemon writes that this type does not name is not
// passed on, so a later daemon's member reaches a page only once Dispatch names it here, and a
// page that links from one of these values checks it first (dispatch://INFRA-4870's "The wait's
// link"): the daemon chooses them.
type legionIssueWaitingOn struct {
	Kind        string     `json:"kind"`
	Ask         string     `json:"ask,omitempty"`
	ArtifactID  string     `json:"artifact_id,omitempty"`
	GateVersion *int       `json:"gate_version,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	AnsweredAt  *time.Time `json:"answered_at,omitempty"`
	AnsweredBy  string     `json:"answered_by,omitempty"`
}

// legionIssueRead is the newest read of a project's daemon: when it was made, whether it succeeded,
// and why it did not, null where it did.
type legionIssueRead struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Error *string   `json:"error"`
}

// getLegionIssue answers GET /api/v1/issues/{key}/legion, for any authenticated caller, as the
// board is. Its one refusal beside authentication is a key Dispatch holds no issue of, which is
// 404 NOT_FOUND as GET /api/v1/issues/{key} answers it (readLegionIssue).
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

// readLegionIssue is GET /api/v1/issues/{key}/legion's body for key, and the legion member GET
// /api/v2/issues/{key} answers with include=legion (getIssueV2), computed from the key alone, so
// the routes and the live view of one issue answer one body through one function. Every read it
// makes is one read-only, repeatable-read transaction, as the board's readSampled is, so
// `configured`, the state and the read answer one moment:
//
//   - for a request, first, what its caller sees, read in that snapshot (snapshotViewerOf), which
//     the state is held to (holdLegionIssueToSight): the sight gate read it before the request's
//     handler ran, and a project the caller lost since then names it no blocker, no place in the
//     line and no ask, whenever the daemon recorded them. The live view's read carries no
//     caller's read, so it reads none here and holds nothing back, as it always has: its body is
//     every subscriber's;
//   - the issue's row, for its project. A key Dispatch holds no issue of is 404 NOT_FOUND in the
//     code and the words writeHandlerError answers pgx.ErrNoRows with, which is GET
//     /api/v1/issues/{key}'s refusal of that key (readIssue), so a mistyped key never reads as an
//     issue the daemon does not record. It is an *apiError, so a live view, which writes no HTTP
//     answer, is refused in the same code and words (viewReads.refusal). GET /api/v2/issues/{key}
//     reads the issue before it asks for this body, so it refuses such a key ISSUE_NOT_FOUND first;
//   - the project's Legion setting. A project with none is the `configured` false body, never an
//     error: this function does not return legion.ErrNoSettings, which the hub would refuse with;
//   - only where the setting exists, the newest read of its daemon (readDaemonRead, the statement
//     the board's header reads) and the issue's state (legion.ReadIssue, which reads the issue's
//     rows and the project's admission row and no other issue's);
//   - in every case, the runs' revision (workflowstore.IssueRunsRevision).
func (s *server) readLegionIssue(ctx context.Context, key string, detail *model.Issue) (legionIssueResponse, error) {
	var answer legionIssueResponse
	err := s.deps.Store.Pool.RunReadOnly(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		answer, err = s.readLegionIssueIn(ctx, tx, key, detail)
		return err
	})
	return answer, err
}

// readLegionIssueIn is readLegionIssue's reads, in tx.
func (s *server) readLegionIssueIn(ctx context.Context, tx pgx.Tx, key string, detail *model.Issue) (legionIssueResponse, error) {
	if _, carried := viewerFrom(ctx); carried {
		var err error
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
	_, err := legion.GetSettings(ctx, tx, answer.Project)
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

// legionIssueStateOf is the answer's state of key as legion.ReadIssue read it, nil where the daemon
// does not record the issue. The blockers are the admission block's, by the one rule the board's
// cards read them through (legion.Admission.Blockers, which BlockersOf reads, [] where it names
// none), and the place in the line by its sibling (legion.Admission.Place).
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

// holdLegionIssueToSight holds state, read from the daemon's admission block and wait, to what
// ctx's viewer sees: a blocker key of an issue of a project the viewer does not see, or of no
// issue but whose prefix names such a project (issueKeyHiddenSQL), is dropped from blocked_by and
// needs; a wait on an ask the viewer does not see is none;
// and the place in the waiting line is counted again over the keys of the line the viewer may
// read, since the daemon's line holds the issues of every project it runs, and both its place and
// its length would count them. A daemon runs issues of more than one project and names them
// alike, so every one of these is read against the viewer rather than against the issue's own
// project (seenIssueKeys, the rule issueKeyHiddenSQL states). An issue the viewer may
// not read keeps no place, and a line whose other issues it may not read is the place its own
// issue has among the ones it may. A viewer that sees every row, and a nil state, are left as
// they are.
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

// legionIssueWaitOf is the answer's wait of key from the daemon's stored waitingOn, nil where the
// issue waits on nothing. The object is decoded through the daemon's own names (its WaitingOnView)
// into the answer's seven members. One where any of the seven does not decode, such as a
// gateVersion that is no integer or a since that is no time, or that names no kind, is nil, and
// logs one warning that names key and holds no value of the object, since the daemon chooses
// those values. The board's card reads three of the members (legion.ParseWait), so such an
// object can still give a card its wait. A negative gateVersion is passed on as stored: the page
// checks a version before it links one.
func legionIssueWaitOf(key string, stored json.RawMessage) *legionIssueWaitingOn {
	if stored == nil {
		return nil
	}
	// The daemon's names, in the order and with the types of legionIssueWaitingOn's members, so
	// the one converts to the other.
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
