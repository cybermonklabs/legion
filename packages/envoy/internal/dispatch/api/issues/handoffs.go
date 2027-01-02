package issues

import (
	"context"
	"encoding/json"

	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var handoffPhasePattern = regexp.MustCompile(contracts.HandoffPhasePattern)

const handoffRequestLimit = 6*contracts.DispatchHandoffBodyMax + 4<<10

var errHandoffTooLarge = core.Errorf(apicode.CapExceededTooLarge,
	"request body exceeds %d bytes: a handoff body is at most %d bytes", handoffRequestLimit, contracts.DispatchHandoffBodyMax)

type createHandoffInput struct {
	Actor       *model.Actor `json:"actor"`
	Body        *string      `json:"body" required:"true"`
	StepSession *string      `json:"step_session"`
}

func (s *Server) createHandoff(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	phase := r.PathValue("phase")
	if !handoffPhasePattern.MatchString(phase) {
		writeHandoffPhaseError(w, r, phase)
		return
	}
	var input createHandoffInput
	if err := core.DecodeJSONWithin(r, &input, handoffBodyLimit.Bytes, errHandoffTooLarge); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.recordHandoffInput(w, r, actor, phase, input)
}

func (s *Server) recordHandoffInput(w http.ResponseWriter, r *http.Request, caller model.Actor, phase string, input createHandoffInput) {
	actor, err := s.BearerSessionActor(r, caller, input.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	stepSession, err := HandoffStepSession(caller, key, actor, input.StepSession)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	text, err := HandoffBodyText(input.Body)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	handoff, err := s.recordHandoff(r.Context(), key, phase, text, actor, stepSession)
	if core.RequestAPIVersion(r) == core.ApiV2 {
		err = core.IssueNotFoundOf(err, key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, handoff)
}

func HandoffBodyText(body *string) (string, error) {
	if body == nil {
		return "", core.Errorf(apicode.HandoffInput, "body is required: the handoff, one JSON object")
	}
	text := pmdoc.LineFeeds(*body)
	if length := len(text); length > contracts.DispatchHandoffBodyMax {
		return "", core.Errorf(apicode.CapExceededTooLarge, "body is %d bytes over the %d-byte limit (%d/%d)",
			length-contracts.DispatchHandoffBodyMax, contracts.DispatchHandoffBodyMax, length, contracts.DispatchHandoffBodyMax)
	}
	if !json.Valid([]byte(text)) || !strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), "{") {
		return "", core.Errorf(apicode.HandoffInput, "body is not one JSON object: a handoff body is a JSON object")
	}
	return text, nil
}

func HandoffStepSession(caller model.Actor, key string, author model.Actor, supplied *string) (*string, error) {
	if supplied == nil {
		return nil, nil
	}
	daemon := core.LegionDaemonSessionOf(key)
	if !author.Proven || author.ID != daemon || !core.OwnDaemonCaller(caller, daemon) {
		return nil, core.Errorf(apicode.HandoffForbidden,
			"step_session is written by %s, the Legion daemon of the issue's own project, on its own broker token holding %s, naming the session of the step the handoff reports; this write records %s %s",
			daemon, model.ScopeLegionStatus, author.Kind, author.ID)
	}
	if strings.TrimSpace(*supplied) == "" {
		return nil, core.Errorf(apicode.HandoffInput,
			"step_session is blank: it names the session of the step the handoff reports")
	}
	return supplied, nil
}

func (s *Server) recordHandoff(ctx context.Context, issueKey, phase, body string, actor model.Actor, stepSession *string) (model.HandoffSummary, error) {
	if err := s.RefuseMissingIssueOnPool(ctx, issueKey); err != nil {
		return model.HandoffSummary{}, err
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.RequireOpenOwner(ctx, tx, core.IssueOwner(issueKey))
	})
	if err != nil {
		return model.HandoffSummary{}, err
	}
	defer tx.Rollback(ctx)
	handoff, err := insertHandoff(ctx, tx, issueKey, phase, body, actor, stepSession)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	event, err := s.AppendEvent(ctx, tx, handoffRecordedEvent(handoff, actor, body))
	if err != nil {
		return model.HandoffSummary{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.HandoffSummary{}, err
	}
	s.Publish(ctx, event)
	return handoff, nil
}

func handoffRecordedEvent(handoff model.HandoffSummary, actor model.Actor, body string) model.Event {
	return model.HandoffRecorded.New(core.IssueOwner(handoff.IssueKey).Event(actor), actor, model.HandoffRecordedEventPayload{
		HandoffID: handoff.ID, Phase: handoff.Phase, Version: handoff.Version, WaitsFor: model.HandoffWaitsFor(body),
	})
}

func insertHandoff(ctx context.Context, tx pgx.Tx, issueKey, phase, body string, actor model.Actor, stepSession *string) (model.HandoffSummary, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return model.HandoffSummary{}, err
	}
	var version int
	if err := store.AsOwnerIn(ctx, tx, store.OwnerNumbersHandoffs, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select coalesce(max(version), 0) + 1 from handoffs where issue_key = $1 and phase = $2`, issueKey, phase).Scan(&version)
	}); err != nil {
		return model.HandoffSummary{}, fmt.Errorf("number the %s handoff of %s: %w", phase, issueKey, err)
	}
	return legionkit.ScanHandoff(tx.QueryRow(ctx, `
		insert into handoffs (issue_key, phase, version, body, author, step_session)
		values ($1, $2, $3, $4, $5, $6)
		returning `+legionkit.HandoffColumns, issueKey, phase, version, body, author, stepSession))
}

func (s *Server) listHandoffs(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	handoffs, err := s.readHandoffSummaries(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	routing.WriteJSON(w, http.StatusOK, handoffs)
}

func (s *Server) readHandoffSummaries(ctx context.Context, key string) ([]model.HandoffSummary, error) {
	var handoffs []model.HandoffSummary
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		handoffs, err = handoffSummariesIn(ctx, tx, key)
		return err
	})
	return handoffs, err
}

func handoffSummariesIn(ctx context.Context, tx pgx.Tx, key string) ([]model.HandoffSummary, error) {
	rows, err := tx.Query(ctx, `
		select `+legionkit.HandoffColumns+`
		from handoffs
		where issue_key = $1
		order by created_at desc, phase, version desc
	`, key)
	if err != nil {
		return nil, err
	}
	handoffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.HandoffSummary, error) {
		return legionkit.ScanHandoff(row)
	})
	if err != nil {
		return nil, err
	}
	summaries := make([]*model.HandoffSummary, len(handoffs))
	for i := range handoffs {
		summaries[i] = &handoffs[i]
	}
	return handoffs, core.ProjectHandoffIdentities(ctx, tx, key, summaries)
}

func (s *Server) getLatestHandoff(w http.ResponseWriter, r *http.Request) {
	issueKey, phase := r.PathValue("key"), r.PathValue("phase")
	if !handoffPhasePattern.MatchString(phase) {
		writeHandoffPhaseError(w, r, phase)
		return
	}
	legionkit.Of(s.Server).WriteHandoff(w, r, fmt.Sprintf("issue %s has no %s handoff", issueKey, phase), `
		select `+legionkit.HandoffColumns+`, body
		from handoffs
		where issue_key = $1 and phase = $2
		order by version desc
		limit 1
	`, issueKey, phase)
}

func writeHandoffPhaseError(w http.ResponseWriter, r *http.Request, phase string) {
	err := handoffPhaseError(phase)
	core.WriteError(w, r, err.Code, err.Message)
}

func handoffPhaseError(phase string) *apicode.Refused {
	return core.InputErrorf("phase", apicode.HandoffInput, "%q is not a handoff phase: %s", phase, contracts.HandoffPhaseRule)
}

func HandoffPhaseRefusal(phase string) error {
	if !handoffPhasePattern.MatchString(phase) {
		return handoffPhaseError(phase)
	}
	return nil
}
