package api

import (
	"bytes"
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
	if human {
		writeError(w, r, apicode.HandoffForbidden, "a handoff is written by an agent session under a bearer token, naming itself in actor")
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

func (s *server) recordHandoffInput(w http.ResponseWriter, r *http.Request, actor model.Actor, phase string, input createHandoffInput) {
	actor, err := bearerSessionActor(r, actor, input.Actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stepSession, err := s.handoffStepSession(r, actor, input.StepSession)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Body == nil {
		writeError(w, r, apicode.HandoffInput, "body is required: the handoff, one JSON object")
		return
	}
	text := pmdoc.LineFeeds(*input.Body)
	body := []byte(text)
	if length := len(body); length > contracts.DispatchHandoffBodyMax {
		writeError(w, r, apicode.CapExceededTooLarge,
			fmt.Sprintf("body is %d bytes over the %d-byte limit (%d/%d)", length-contracts.DispatchHandoffBodyMax, contracts.DispatchHandoffBodyMax, length, contracts.DispatchHandoffBodyMax))
		return
	}
	if !json.Valid(body) || !bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{")) {
		writeError(w, r, apicode.HandoffInput, "body is not one JSON object: a handoff body is a JSON object")
		return
	}
	handoff, err := s.recordHandoff(r.Context(), r.PathValue("key"), phase, text, actor, stepSession)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, handoff)
}

func (s *server) handoffStepSession(r *http.Request, author model.Actor, supplied *string) (*string, error) {
	if supplied == nil {
		return nil, nil
	}
	key := r.PathValue("key")
	daemon := model.Actor{Kind: "session", ID: legionDaemonSessionOf(key)}
	if !author.Proven || author.ID != daemon.ID || !s.isIssueDaemon(r, daemon, key) {
		return nil, errorf(apicode.HandoffForbidden,
			"step_session is written by %s, the Legion daemon of the issue's own project, on its own broker token holding %s, naming the session of the step the handoff reports; this write records %s %s",
			daemon.ID, model.ScopeLegionStatus, author.Kind, author.ID)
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

type handoffHistoryPage struct {
	Handoffs  []model.HandoffSummary `json:"handoffs"`
	Before    *string                `json:"before"`
	Remaining int                    `json:"remaining"`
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
	query := r.URL.Query()
	page, err := parseThreadPage(query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if page != nil {
		if page.author != "" {
			writeError(w, r, apicode.InvalidQuery, "author is not a handoff history filter")
			return
		}
		s.listHandoffHistoryPage(w, r, *page)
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

func (s *server) listHandoffHistoryPage(w http.ResponseWriter, r *http.Request, page threadPage) {
	var at, id any
	if page.before != nil {
		at, id = page.before.at, page.before.id
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		select `+handoffColumns+`, count(*) over ()
		from handoffs
		where issue_key = $1 and ($2::timestamptz is null or (created_at, id) < ($2, $3::uuid))
		order by created_at desc, handoffs.id desc
		limit $4
	`, r.PathValue("key"), at, id, page.limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var total int
	handoffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.HandoffSummary, error) {
		return scanHandoff(row, &total)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if handoffs == nil {
		handoffs = []model.HandoffSummary{}
	}
	result := handoffHistoryPage{Handoffs: handoffs, Remaining: total - len(handoffs)}
	if result.Remaining > 0 {
		last := handoffs[len(handoffs)-1]
		result.Before = new((threadPosition{at: last.CreatedAt, id: last.ID}).cursor())
	}
	WriteJSON(w, http.StatusOK, result)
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
	writeError(w, r, apicode.HandoffInput,
		fmt.Sprintf("%q is not a handoff phase: %s", phase, contracts.HandoffPhaseRule))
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
