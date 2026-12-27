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

var handoffPhasePattern = regexp.MustCompile(contracts.HandoffPhasePattern)

const handoffRequestLimit = 6*contracts.DispatchHandoffBodyMax + 4<<10

const (
	handoffWritePattern = "/api/v1/issues/{key}/handoffs/{phase}"
	handoffWriteRoute   = http.MethodPost + " " + handoffWritePattern
)

var errHandoffTooLarge = errorf(apicode.CapExceededTooLarge,
	"request body exceeds %d bytes: a handoff body is at most %d bytes", handoffRequestLimit, contracts.DispatchHandoffBodyMax)

const handoffColumns = `id::text, issue_key, phase, version, author, created_at, check_states_serial, step_session`

type createHandoffInput struct {
	Actor       *model.Actor `json:"actor"`
	Body        *string      `json:"body" required:"true"`
	StepSession *string      `json:"step_session"`
}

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

func handoffCallerRefusal(human bool) error {
	if human {
		return errorf(apicode.HandoffForbidden, "a handoff is written by an agent session under a bearer token, naming itself in actor")
	}
	return nil
}

func handoffBodyText(body *string) (string, error) {
	if body == nil {
		return "", errorf(apicode.HandoffInput, "body is required: the handoff, one JSON object")
	}
	text := pmdoc.LineFeeds(*body)
	if length := len(text); length > contracts.DispatchHandoffBodyMax {
		return "", errorf(apicode.CapExceededTooLarge, "body is %d bytes over the %d-byte limit (%d/%d)",
			length-contracts.DispatchHandoffBodyMax, contracts.DispatchHandoffBodyMax, length, contracts.DispatchHandoffBodyMax)
	}
	if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "{") {
		return "", errorf(apicode.HandoffInput, "body is not one JSON object: a handoff body is a JSON object")
	}
	return text, nil
}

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

func (s *server) recordHandoff(ctx context.Context, issueKey, phase, body string, actor model.Actor, stepSession *string) (model.HandoffSummary, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.requireOpenOwner(ctx, tx, issueOwner(issueKey)); err != nil {
		return model.HandoffSummary{}, err
	}
	handoff, err := insertHandoff(ctx, tx, issueKey, phase, body, actor, stepSession)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	event, err := s.appendEvent(ctx, tx, handoffRecordedEvent(handoff, actor, body))
	if err != nil {
		return model.HandoffSummary{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.HandoffSummary{}, err
	}
	s.publish(ctx, event)
	return handoff, nil
}

func handoffRecordedEvent(handoff model.HandoffSummary, actor model.Actor, body string) model.Event {
	return issueOwner(handoff.IssueKey).event("handoff.recorded", actor, model.HandoffRecordedEventPayload{
		HandoffID: handoff.ID, Phase: handoff.Phase, Version: handoff.Version, WaitsFor: model.HandoffWaitsFor(body),
	})
}

func insertHandoff(ctx context.Context, tx pgx.Tx, issueKey, phase, body string, actor model.Actor, stepSession *string) (model.HandoffSummary, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	return scanHandoff(tx.QueryRow(ctx, `
		insert into handoffs (issue_key, phase, version, body, author, step_session)
		select $1::text, $2::text, coalesce(max(version), 0) + 1, $3::text, $4::jsonb, $5::text
		from handoffs where issue_key = $1::text and phase = $2::text
		returning `+handoffColumns, issueKey, phase, body, author, stepSession))
}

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

const handoffByIDQuery = `
		select ` + handoffColumns + `, body from handoffs where id = $1
	`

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

func writeHandoffPhaseError(w http.ResponseWriter, r *http.Request, phase string) {
	err := handoffPhaseError(phase)
	writeError(w, r, err.code, err.message)
}

func handoffPhaseError(phase string) *apiError {
	return inputErrorf("phase", apicode.HandoffInput, "%q is not a handoff phase: %s", phase, contracts.HandoffPhaseRule)
}

func handoffPhaseRefusal(phase string) error {
	if !handoffPhasePattern.MatchString(phase) {
		return handoffPhaseError(phase)
	}
	return nil
}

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
