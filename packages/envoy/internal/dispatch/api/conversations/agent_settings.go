package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const heldMessagesChange = "held_messages"

var (
	heldReportUnprovenRefusal   = apicode.Refusal{Condition: apicode.HeldReportSessionUnproven, Code: apicode.SessionScope}
	heldReportInvalidRefusal    = apicode.Refusal{Condition: apicode.HeldReportInvalid, Code: apicode.InvalidBody}
	heldReportUnrecordedRefusal = apicode.Refusal{Condition: apicode.HeldReportSessionUnrecorded, Code: apicode.SessionUnrecorded}
)

// agentChangeInput is one change of an agent's session: the report of its held messages by the session itself, which
// actor can name, or a new model or thinking level by a person.
type agentChangeInput struct {
	Actor        *model.Actor       `json:"actor"`
	HeldMessages *core.HeldMessages `json:"held_messages,omitempty"`
	Model        string             `json:"model,omitempty"`
	Thinking     string             `json:"thinking,omitempty"`
}

var agentChanges = []string{heldMessagesChange, agentstream.Model, agentstream.Thinking}

var _ routing.JSONBodyValidator = (*agentChangeInput)(nil)

func (input *agentChangeInput) ValidateJSONBody(body []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	var changes []string
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if slices.Contains(agentChanges, name) {
			changes = append(changes, name)
		} else if name != "actor" {
			return core.Errorf(apicode.InvalidBody, "The body names %q. It takes one change: held_messages, model or thinking.", name)
		}
	}
	switch len(changes) {
	case 0:
		return core.Errorf(apicode.InvalidBody, "The body names no change. Give held_messages: {count, reason}, model or thinking.")
	case 1:
	default:
		return core.Errorf(apicode.InvalidBody, "The body names both %s and %s. Give one change in each request.", changes[0], changes[1])
	}
	input.HeldMessages, input.Model, input.Thinking = nil, "", ""
	raw := members[changes[0]]
	if changes[0] == heldMessagesChange {
		held, err := heldReport(raw)
		input.HeldMessages = held
		return err
	}
	if _, named := members["actor"]; named {
		return core.Errorf(apicode.InvalidBody, "The body names actor beside %s. A person makes this change, and the request's sign-in names the person.", changes[0])
	}
	// The raw member, not the decoded field: the decoder keeps a string under a repeated name that is null.
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil || value == nil || *value == "" {
		return core.Errorf(apicode.InvalidBody, "The new value of %s is empty or null.", changes[0])
	}
	if changes[0] == agentstream.Thinking {
		input.Thinking = *value
	} else {
		input.Model = *value
	}
	return nil
}

func (agentChangeInput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	for _, name := range []string{agentstream.Model, agentstream.Thinking} {
		schema.Properties[name].TypeObject.WithMinLength(1)
	}
	closed := false
	schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &closed})
	for _, name := range agentChanges {
		schema.OneOf = append(schema.OneOf, jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{name}}})
	}
	return nil
}

func heldReport(raw json.RawMessage) (*core.HeldMessages, error) {
	var held map[string]json.RawMessage
	if err := json.Unmarshal(raw, &held); err != nil {
		return nil, core.InvalidJSONBody(err)
	}
	if held == nil {
		return nil, core.Errorf(apicode.InvalidBody, "The body names no change. Give held_messages: {count, reason}.")
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if name != "count" && name != "reason" {
			return nil, core.Errorf(apicode.InvalidBody, "held_messages names %q. It takes count and reason.", name)
		}
	}
	var count *int
	var reason string
	rawReason, reasoned := held["reason"]
	if reasoned {
		if err := json.Unmarshal(rawReason, &reason); err != nil {
			return nil, core.InvalidJSONBody(err)
		}
	}
	switch countErr := json.Unmarshal(held["count"], &count); {
	case countErr != nil || count == nil || *count < 0 || !core.FitsIntegerColumn(*count):
		return nil, core.Errorf(apicode.InvalidBody, "held_messages.count is the number of messages the session holds: an integer from 0 to %d.", core.MaxIntegerColumn)
	case *count == 0 && reasoned:
		return nil, core.Errorf(apicode.InvalidBody, "A count of 0 holds nothing and takes no reason: leave held_messages.reason out.")
	case *count > 0 && !slices.Contains(model.HeldMessageReasons, reason):
		return nil, core.Errorf(apicode.InvalidBody, "A count above 0 takes a reason in held_messages.reason, one of %v.", model.HeldMessageReasons)
	}
	return &core.HeldMessages{Count: *count, Reason: reason}, nil
}

// setting names the setting that a person's valid change gives, and its new value.
func (input agentChangeInput) setting() (setting, value string) {
	if input.Thinking != "" {
		return agentstream.Thinking, input.Thinking
	}
	return agentstream.Model, input.Model
}

// agentSettingResponse says what became of the change and holds its new value, except where the agent refused it.
type agentSettingResponse struct {
	Outcome      string             `json:"outcome" enum:"set,refused"`
	Reason       string             `json:"reason,omitempty"`
	HeldMessages *core.HeldMessages `json:"held_messages,omitempty"`
	Model        string             `json:"model,omitempty"`
	Thinking     string             `json:"thinking,omitempty"`
}

const settingForFullMembers = "the model and the thinking level of an agent are served to no restricted member"

func (s *Server) changeAgent(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[agentChangeInput](r)
	if input.HeldMessages != nil {
		s.changeHeldMessages(w, r, input.Actor, *input.HeldMessages)
		return
	}
	s.HoldOpenViewer(settingForFullMembers, s.changeAgentSetting)(w, r)
}

const noSettingResponder = "no session is listening for the change"

func (s *Server) showsAgent(w http.ResponseWriter, r *http.Request, sessionID, unseen string) bool {
	seen, err := s.SeesAgent(r.Context(), w, sessionID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !seen {
		writeAgentInterruptNoAnswer(w, r, unseen, "no_responder")
	}
	return seen
}

func (s *Server) changeAgentSetting(w http.ResponseWriter, r *http.Request) {
	clock := s.Clock()
	started := clock.Now()
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sessionID, ok := agentSessionUUID(w, r)
	if !ok {
		return
	}
	setting, value := core.V2Body[agentChangeInput](r).setting()
	if s.Deps.AgentStream == nil {
		core.WriteError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}
	if !s.showsAgent(w, r, sessionID, noSettingResponder) {
		return
	}

	ctx := core.OutlivingTheClient(r)
	wait, cancel := clock.WithTimeout(ctx, stopAnswerWait)
	defer cancel()
	err := s.Deps.AgentStream.Set(wait, sessionID, setting, value, agentWriter(actor))
	elapsed := clock.Now().Sub(started)

	answer := agentSettingResponse{Outcome: "set"}
	outcome, cause := "no_answer", ""
	var refused *agentstream.Refused
	switch {
	case err == nil, errors.As(err, &refused):
		switch {
		case refused != nil:
			answer.Outcome, answer.Reason = "refused", refused.Reason
		case setting == agentstream.Thinking:
			answer.Thinking = value
		default:
			answer.Model = value
		}
		outcome = answer.Outcome
		conversationkit.PartialWriteRecipients(r.Context())
		s.answerIfSeen(ctx, w, r, sessionID, noSettingResponder, func() { core.WriteJSON(w, http.StatusOK, answer) })
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		writeAgentInterruptNoAnswer(w, r, noSettingResponder, cause)
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		s.answerIfSeen(ctx, w, r, sessionID, noSettingResponder, func() {
			writeAgentInterruptNoAnswer(w, r, "the session did not answer the change in time. The setting may still change.", cause)
		})
	case errors.Is(err, agentstream.ErrTooManyViews):
		cause = "too_many_views"
		core.WriteError(w, r, apicode.StreamUnavailable, core.TooManyAgentViews)
	default:
		cause = "transport"
		core.WriteError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request the change")
	}
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent setting", actor, sessionID, outcome, cause, elapsed,
			slog.String("setting", setting))
	})
}

func (s *Server) changeHeldMessages(w http.ResponseWriter, r *http.Request, actor *model.Actor, held core.HeldMessages) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	addressed, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if human || core.WritingSession(caller, actor, addressed) != addressed {
		s.RefuseCaller(w, r, core.CallerRule{Kind: core.CallerNamedSessionForAPI})
		return
	}
	session, err := s.BearerSessionActor(r, caller, actor)
	if err == nil {
		err = s.writeHeldMessages(r.Context(), session, held)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, agentSettingResponse{Outcome: "set", HeldMessages: &held})
}

const lockSessionHeld = `
	select coalesce(s.held_count, 0), coalesce(s.held_reason, ''), not $2::boolean and exists (
		select from public.projects p
		where p.proven_sessions and (p.key = s.project_key or p.key = any(s.target_project_keys)
			or p.key in (select written.project_key from public.session_projects written where written.session_id = s.id)))
	from public.agent_sessions s
	where s.id = $1
	for no key update of s`

func (s *Server) writeHeldMessages(ctx context.Context, session model.Actor, held core.HeldMessages) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var stored core.HeldMessages
	var unproven bool
	err = tx.QueryRow(ctx, lockSessionHeld, session.ID, session.Proven).Scan(&stored.Count, &stored.Reason, &unproven)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return core.Errorf(apicode.SessionUnrecorded, "Dispatch holds no record of the session %s yet, so its held messages were not written; send the report again", session.ID)
	case err != nil:
		return fmt.Errorf("lock the row of the session %s: %w", session.ID, err)
	case unproven:
		return core.Errorf(apicode.SessionScope, "a project of the session %s records proven sessions, and this credential does not prove the session: report its held messages with the session's own credential", session.ID)
	case stored == held:
		return nil
	}
	if _, err := tx.Exec(ctx, `update public.agent_sessions set held_count = nullif($2::bigint, 0), held_reason = nullif($3::text, '') where id = $1`,
		session.ID, held.Count, held.Reason); err != nil {
		return fmt.Errorf("write the held messages of the session %s: %w", session.ID, err)
	}
	return tx.Commit(ctx)
}
