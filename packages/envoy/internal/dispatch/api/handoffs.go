package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// handoffPhasePattern is a handoff's phase, the routes' {phase}: a lowercase slug. Legion writes
// plan, implement, test and review. The handoffs.phase check (migration 20261101144901_handoffs) holds the same rule,
// generated from contracts' HANDOFF_PHASE_PATTERN, which the dispatch command checks too.
var handoffPhasePattern = regexp.MustCompile(contracts.HandoffPhasePattern)

// handoffRequestLimit is the most a handoff write's request may hold. The body travels as a JSON
// string, whose escaping can make each byte of the object up to six on the wire (a client that
// writes < as \u003c, or a two-byte character as \u00e9), so a body at the cap must fit six times
// over beside the actor; the cap itself is checked on the decoded body.
const handoffRequestLimit = 6*contracts.DispatchHandoffBodyMax + 4<<10

// handoffWritePattern is the handoff write's route pattern, and handoffWriteRoute that route:
// with the two markdown round trips, one of the three JSON routes whose body limit is its own
// rather than maxJSONRequestBytes (routeBody), with errHandoffTooLarge the refusal past it, so the
// drain, the keyed layer and createHandoff answer a body too large for it alike.
const (
	handoffWritePattern = "/api/v1/issues/{key}/handoffs/{phase}"
	handoffWriteRoute   = http.MethodPost + " " + handoffWritePattern
)

var errHandoffTooLarge = errorf(apicode.CapExceededTooLarge,
	"request body exceeds %d bytes: a handoff body is at most %d bytes", handoffRequestLimit, contracts.DispatchHandoffBodyMax)

// handoffColumns is the handoffs select list scanHandoff reads, in scan order.
const handoffColumns = `id::text, issue_key, phase, version, author, created_at, check_states_serial, step_session`

type createHandoffInput struct {
	Actor *model.Actor `json:"actor"`
	Body  *string      `json:"body" required:"true"`
	// StepSession is the session of the step the handoff reports, which only the Legion daemon of
	// the issue's own project writes, and which it writes as itself (handoffStepSession).
	StepSession *string `json:"step_session"`
}

// createHandoff records one phase handoff: POST /api/v1/issues/{key}/handoffs/{phase}. Only a
// bearer naming a session writes one, as itself (bearerSessionActor); the Legion daemon of the
// issue's own project also carries step_session, the session of the step it reports
// (handoffStepSession). The version is the next of the issue's
// phase, taken under the issue's owner lock, and handoff.recorded is appended in the same
// transaction. A handoff gets no write advice and no reference edges, and its event notifies no one
// (events.Broker.Notify wakes on a person's writes only).
func (s *server) createHandoff(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if err := handoffCallerRefusal(human); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	phase := r.PathValue("phase")
	if !handoffPhasePattern.MatchString(phase) {
		writeHandoffPhaseError(w, r, phase)
		return
	}
	var input createHandoffInput
	if err := decodeJSONWithin(r, &input, handoffBodyLimit.Bytes, handoffBodyLimit.TooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.recordHandoffInput(w, r, actor, phase, input)
}

// recordHandoffInput records input as the next version of phase on the issue the path's {key}
// names, by the bearer caller optionalActor resolved as caller, once the route has held the caller
// to a bearer, read the phase and read the body within the handoff's own limit: the work of POST
// /api/v1/issues/{key}/handoffs/{phase} and POST /api/v2/issues/{key}/handoffs. It answers 201 the
// handoff without its body, or the refusal.
func (s *server) recordHandoffInput(w http.ResponseWriter, r *http.Request, caller model.Actor, phase string, input createHandoffInput) {
	actor, err := bearerSessionActor(r, caller, input.Actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	stepSession, err := handoffStepSession(caller, key, actor, input.StepSession)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	text, err := handoffBodyText(input.Body)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	handoff, err := s.recordHandoff(r.Context(), key, phase, text, actor, stepSession)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, handoff)
}

// handoffCallerRefusal refuses a handoff from a person at a browser (human): only an agent session
// writes one, under a bearer token, 403 HANDOFF_FORBIDDEN.
func handoffCallerRefusal(human bool) error {
	if human {
		return errorf(apicode.HandoffForbidden, "a handoff is written by an agent session under a bearer token, naming itself in actor")
	}
	return nil
}

// handoffBodyText is a handoff's body as it is stored, or its refusal: no body, or one that is
// not one JSON object, is 400 HANDOFF_INPUT, and one over the cap 413 REQUEST_TOO_LARGE.
func handoffBodyText(body *string) (string, error) {
	if body == nil {
		return "", errorf(apicode.HandoffInput, "body is required: the handoff, one JSON object")
	}
	// The body is stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores is.
	// Valid JSON holds a raw carriage return only as whitespace between its tokens, so the stored
	// body is the same JSON value as the one sent; it is read so before the cap and the checks below.
	text := pmdoc.LineFeeds(*body)
	if length := len(text); length > contracts.DispatchHandoffBodyMax {
		return "", errorf(apicode.CapExceededTooLarge, "body is %d bytes over the %d-byte limit (%d/%d)",
			length-contracts.DispatchHandoffBodyMax, contracts.DispatchHandoffBodyMax, length, contracts.DispatchHandoffBodyMax)
	}
	// One valid JSON value whose first token opens an object is one JSON object. Valid JSON holds
	// a raw control character only as whitespace between tokens, never a NUL, so a body that passes
	// holds nothing a text column refuses.
	if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "{") {
		return "", errorf(apicode.HandoffInput, "body is not one JSON object: a handoff body is a JSON object")
	}
	return text, nil
}

// handoffStepSession is the session of the step a handoff reports, or nil where the body names
// none. An agent writing the handoff of its own step names none: there the author is that session.
// The Legion daemon of the issue's own project writes the handoff a step's completion carries once
// the step's own session has gone; it writes it as itself, its broker token proving
// legion-daemon:<the issue's project> and holding legion-status, and names in step_session the
// session that held the step.
//
// Only that caller may name one, so the author must be proven: a broker token proved its session
// (model.Actor.Proven), and that session is legion-daemon:<the issue's project> with legion-status
// (ownDaemonCaller, of caller, the actor optionalActor resolved). The shared token or a
// service-account token naming the daemon's session in the body proves no session; the daemon of
// another project, which isIssueDaemon lets write the issue's other records as itself, is not the
// issue's daemon; and every ordinary session is neither. Each is refused 403 HANDOFF_FORBIDDEN,
// which names the writer the request records: the session a broker token proved, or, for a
// credential that proves none, the session the body gave. A step_session of blank text names no
// session and is 400 HANDOFF_INPUT. The stored text is the session as sent: it names a session, as
// an actor's id does.
func handoffStepSession(caller model.Actor, key string, author model.Actor, supplied *string) (*string, error) {
	if supplied == nil {
		return nil, nil
	}
	daemon := legionDaemonSessionOf(key)
	if !author.Proven || author.ID != daemon || !ownDaemonCaller(caller, daemon) {
		return nil, errorf(apicode.HandoffForbidden,
			"step_session is written by %s, the Legion daemon of the issue's own project, on its own broker token holding %s, naming the session of the step the handoff reports; this write records %s %s",
			daemon, model.ScopeLegionStatus, author.Kind, author.ID)
	}
	if strings.TrimSpace(*supplied) == "" {
		return nil, errorf(apicode.HandoffInput,
			"step_session is blank: it names the session of the step the handoff reports")
	}
	return supplied, nil
}

// recordHandoff writes the handoff as the next version of the issue's phase and appends its
// handoff.recorded, in one transaction that first locks the open issue. No phase waits for the
// check states its issue's results changed, as in legion-envoy-v37.0.0: this release appends no
// check.state_changed (check_states.go's publish), so a test handoff stores no check states
// serial, and a wait for the settler's marks would guard nothing a reader reads while it could
// refuse with 503 CHECK_STATES_UNSETTLED a handoff that release records, which the keyed layer
// keeps under the request's key while that release's clients ask again under the key after every
// 5xx. So check_states_serial stays unset, as legion-envoy-v37.0.0 leaves it, and a reader that
// takes a stored serial as the count of the issue's state events never reads 0 for states that
// settled. A release that appends the state events and stores serials again restores the fence
// with them: a test handoff that waits for its issue's due marks before its transaction opens and
// reads the serial under the owner lock the settler takes too. stepSession, the session of the
// step a daemon's handoff reports (handoffStepSession), is stored as sent, and is null on every
// handoff an agent writes of its own step.
func (s *server) recordHandoff(ctx context.Context, issueKey, phase, body string, actor model.Actor, stepSession *string) (model.HandoffSummary, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.requireOpenOwner(ctx, tx, issueOwner(issueKey)); err != nil {
		return model.HandoffSummary{}, err
	}
	handoff, err := scanHandoff(tx.QueryRow(ctx, `
		insert into handoffs (issue_key, phase, version, body, author, step_session)
		select $1::text, $2::text, coalesce(max(version), 0) + 1, $3::text, $4::jsonb, $5::text
		from handoffs where issue_key = $1::text and phase = $2::text
		returning `+handoffColumns, issueKey, phase, body, author, stepSession))
	if err != nil {
		return model.HandoffSummary{}, err
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(issueKey).event("handoff.recorded", actor, model.HandoffRecordedEventPayload{
		HandoffID: handoff.ID, Phase: handoff.Phase, Version: handoff.Version,
	}))
	if err != nil {
		return model.HandoffSummary{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.HandoffSummary{}, err
	}
	s.publish(ctx, event)
	return handoff, nil
}

// listHandoffs is every handoff of one issue without its body, newest first: GET
// /api/v1/issues/{key}/handoffs. A closed issue's handoffs read as an open one's.
func (s *server) listHandoffs(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select `+handoffColumns+`
		from handoffs
		where issue_key = $1
		order by created_at desc, phase, version desc
	`, r.PathValue("key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	handoffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.HandoffSummary, error) {
		return scanHandoff(row)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, handoffs)
}

// getLatestHandoff is the newest handoff of one phase of an issue, with its body: GET
// /api/v1/issues/{key}/handoffs/{phase}/latest.
func (s *server) getLatestHandoff(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	issueKey, phase := r.PathValue("key"), r.PathValue("phase")
	if !handoffPhasePattern.MatchString(phase) {
		writeHandoffPhaseError(w, r, phase)
		return
	}
	s.writeHandoff(w, r, fmt.Sprintf("issue %s has no %s handoff", issueKey, phase), `
		select `+handoffColumns+`, body
		from handoffs
		where issue_key = $1 and phase = $2
		order by version desc
		limit 1
	`, issueKey, phase)
}

// getHandoff is one handoff by id, with its body: GET /api/v1/handoffs/{id}.
func (s *server) getHandoff(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	if !requireUUIDPath(w, r, "handoff", apicode.HandoffIDInput) {
		return
	}
	id := r.PathValue("id")
	s.writeHandoff(w, r, "handoff "+id+" not found", handoffByIDQuery, id)
}

// handoffByIDQuery is the one handoff whose id is $1, with its body, which GET /api/v1/handoffs/{id}
// and GET /api/v2/handoffs/{id} both read.
const handoffByIDQuery = `
		select ` + handoffColumns + `, body from handoffs where id = $1
	`

// writeHandoff answers the one handoff query selects (handoffColumns, then body), or 404
// HANDOFF_NOT_FOUND with missing when it selects none. A caller that asked for the trees is given
// the tree of each text the body's card draws (handoffRead), each read where it stands
// (shapeBuilt): they are values inside the body, which no writer stores a tree of.
func (s *server) writeHandoff(w http.ResponseWriter, r *http.Request, missing, query string, args ...any) {
	var read handoffRead
	summary, err := scanHandoff(s.deps.Store.Pool.QueryRow(r.Context(), query, args...), &read.Body)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.HandoffNotFound, missing)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read.HandoffSummary = summary
	shapeBuilt(wantsDisplayTrees(r), read.shape)
	WriteJSON(w, http.StatusOK, read)
}

// writeHandoffPhaseError refuses a phase that is not a handoff phase (handoffPhaseError).
func writeHandoffPhaseError(w http.ResponseWriter, r *http.Request, phase string) {
	err := handoffPhaseError(phase)
	writeError(w, r, err.code, err.message)
}

// handoffPhaseError is the refusal of a phase that is not a handoff phase, with the rule, worded
// once in contracts (HANDOFF_PHASE_RULE_WORDS) so the dispatch command and the server say the same
// thing.
func handoffPhaseError(phase string) *apiError {
	return errorf(apicode.HandoffInput, "%q is not a handoff phase: %s", phase, contracts.HandoffPhaseRule)
}

// scanHandoff decodes one handoffColumns row; extra receives any columns selected after them. A
// null check_states_serial, every handoff this release writes and every one an earlier release
// wrote for another phase or before the column, leaves CheckStatesSerial nil, which a read leaves
// out, and a null step_session, every handoff an agent writes of its own step and each one written
// before that column, leaves StepSession nil the same way.
func scanHandoff(row pgx.Row, extra ...any) (model.HandoffSummary, error) {
	var handoff model.HandoffSummary
	var author []byte
	dest := append([]any{
		&handoff.ID, &handoff.IssueKey, &handoff.Phase, &handoff.Version, &author, &handoff.CreatedAt, &handoff.CheckStatesSerial, &handoff.StepSession,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return model.HandoffSummary{}, err
	}
	if err := json.Unmarshal(author, &handoff.Author); err != nil {
		return model.HandoffSummary{}, fmt.Errorf("decode handoff author: %w", err)
	}
	return handoff, nil
}
