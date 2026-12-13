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
	RunsRevision int64 `json:"runs_revision"`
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
	answer, err := s.readLegionIssue(r.Context(), r.PathValue("key"))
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
func (s *server) readLegionIssue(ctx context.Context, key string) (legionIssueResponse, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return legionIssueResponse{}, err
	}
	defer tx.Rollback(ctx)
	answer := legionIssueResponse{Issue: key}
	if err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&answer.Project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return legionIssueResponse{}, errorf(apicode.NotFound, "not found")
		}
		return legionIssueResponse{}, err
	}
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
		current, err := legion.ReadIssue(ctx, tx, answer.Project, key)
		if err != nil {
			return legionIssueResponse{}, err
		}
		if current.Recorded {
			population, err := readLegionPopulation(ctx, tx, current.Admission, legionReferenceKeys{issues: []string{key}}, current.State.WaitingOn)
			if err != nil {
				return legionIssueResponse{}, err
			}
			current.Admission = population.admission(current.Admission)
			// Decode the original known members once, before filtering references can omit one.
			// A malformed member must keep the existing nil answer and warning.
			answer.State = legionIssueStateOf(key, current)
			maskLegionDecodedWait(population, answer.State.WaitingOn)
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

// legionPopulation is the one visibility boundary for a request's Legion rows. Every projection
// uses its sight; a viewer that sees every project keeps the stored rows without another read.
type legionPopulation struct {
	restricted bool
	sight      referenceSight
	judged     referenceSight
	viewer     model.Viewer
}

type legionReferenceKeys struct {
	issues, asks, artifacts []string
}

func (keys *legionReferenceKeys) add(kind, key string) {
	switch kind {
	case "issue":
		keys.issues = append(keys.issues, key)
	case "ask":
		keys.asks = append(keys.asks, key)
	case "artifact":
		keys.artifacts = append(keys.artifacts, key)
	}
}

// readLegionPopulation judges every collected reference and current wait in one existing batch.
// Current and historical waits read their reference paths from the same declaration.
func readLegionPopulation(ctx context.Context, q queryer, admission *legion.Admission, keys legionReferenceKeys, waits ...json.RawMessage) (legionPopulation, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return legionPopulation{}, nil
	}
	keys.issues = legionAdmissionKeys(keys.issues, admission)
	for _, wait := range waits {
		named, err := legionObservationKeys(legionObservationItem{Field: legion.FieldWaitingOn, Value: wait})
		if err != nil {
			return legionPopulation{}, err
		}
		keys.asks = append(keys.asks, named.asks...)
		keys.artifacts = append(keys.artifacts, named.artifacts...)
	}
	sight, err := hiddenReferences(ctx, q, keys.issues, keys.asks, keys.artifacts)
	if err != nil {
		return legionPopulation{}, err
	}
	judged := referenceSight{}
	for _, key := range keys.issues {
		if key != "" {
			judged.issues = markHidden(judged.issues, key)
		}
	}
	for _, key := range keys.asks {
		if key != "" {
			judged.asks = markHidden(judged.asks, key)
		}
	}
	for _, key := range keys.artifacts {
		if key != "" {
			judged.artifacts = markHidden(judged.artifacts, key)
		}
	}
	return legionPopulation{restricted: true, sight: sight, judged: judged, viewer: viewer}, nil
}

// hidesReference fails closed when the one batch did not judge a key.
func (p legionPopulation) hidesReference(kind, key string) bool {
	if !p.restricted {
		return false
	}
	var judged, hidden bool
	switch kind {
	case "issue":
		judged, hidden = p.judged.issues[key], p.sight.issues[key]
	case "ask":
		judged, hidden = p.judged.asks[key], p.sight.asks[key]
	case "artifact":
		judged, hidden = p.judged.artifacts[key], p.sight.artifacts[key]
	}
	return !judged || hidden
}

func (p legionPopulation) hidesIssue(key string) bool {
	return key != "" && p.hidesReference("issue", key)
}

// legionAdmissionKeys adds every issue named by an admission block to the request's batch.
func legionAdmissionKeys(keys []string, admission *legion.Admission) []string {
	if admission == nil {
		return keys
	}
	keys = append(keys, admission.Waiting...)
	keys = append(keys, admission.Active...)
	keys = append(keys, admission.Trees...)
	if admission.Rank != nil {
		keys = append(keys, admission.Rank.Order...)
	}
	for _, blocked := range admission.Blocked {
		keys = append(keys, blocked.Issue)
		keys = append(keys, blocked.BlockedBy...)
	}
	return keys
}

// admission projects a copy of the block over the population, preserving list order and the
// stored snapshot. The viewer, not whether a key was removed, chooses this projection.
func (p legionPopulation) admission(admission *legion.Admission) *legion.Admission {
	if admission == nil || !p.restricted || len(p.sight.issues) == 0 {
		return admission
	}
	sight := p.sight
	masked := *admission
	masked.Waiting = visibleLegionKeys(admission.Waiting, sight)
	masked.Active = visibleLegionKeys(admission.Active, sight)
	masked.Trees = visibleLegionKeys(admission.Trees, sight)
	if admission.Rank != nil && slices.ContainsFunc(admission.Rank.Order, sight.hidesIssue) {
		rank := *admission.Rank
		rank.Order = visibleLegionKeys(rank.Order, sight)
		masked.Rank = &rank
	}
	if slices.ContainsFunc(admission.Blocked, func(blocked legion.BlockedIssue) bool {
		return sight.hidesIssue(blocked.Issue) || slices.ContainsFunc(blocked.BlockedBy, sight.hidesIssue)
	}) {
		masked.Blocked = slices.DeleteFunc(slices.Clone(admission.Blocked), func(blocked legion.BlockedIssue) bool {
			return sight.hidesIssue(blocked.Issue)
		})
		for index, blocked := range masked.Blocked {
			masked.Blocked[index].BlockedBy = visibleLegionKeys(blocked.BlockedBy, sight)
		}
	}
	return &masked
}

// visibleLegionKeys preserves an unchanged list, and copies only a list that loses a key.
func visibleLegionKeys(keys []string, sight referenceSight) []string {
	if !slices.ContainsFunc(keys, sight.hidesIssue) {
		return keys
	}
	return slices.DeleteFunc(slices.Clone(keys), sight.hidesIssue)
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

// maskLegionDecodedWait bridges a successfully decoded current wait to the same reference
// filter historical waits use. Its other facts and the decoder's rejection semantics stay put.
func maskLegionDecodedWait(population legionPopulation, wait *legionIssueWaitingOn) {
	if !population.restricted || wait == nil {
		return
	}
	fields := map[string]any{}
	if wait.Ask != "" {
		fields["ask"] = wait.Ask
	}
	if wait.ArtifactID != "" {
		fields["artifactId"] = wait.ArtifactID
	}
	if wait.GateVersion != nil {
		fields["gateVersion"] = wait.GateVersion
	}
	projectLegionObservationReferences(population, legionObservationKindOf(legion.FieldWaitingOn), fields)
	if _, kept := fields["ask"]; !kept {
		wait.Ask = ""
	}
	if _, kept := fields["artifactId"]; !kept {
		wait.ArtifactID = ""
	}
	if _, kept := fields["gateVersion"]; !kept {
		wait.GateVersion = nil
	}
}
