package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// agentSettingInput changes one setting of an agent: it holds exactly one of model and thinking, with the new value.
type agentSettingInput struct {
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

var _ routing.JSONBodyValidator = (*agentSettingInput)(nil)

func (input *agentSettingInput) ValidateJSONBody(body []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	names := slices.Sorted(maps.Keys(members))
	for _, name := range names {
		if name != agentstream.Model && name != agentstream.Thinking {
			return core.Errorf(apicode.SettingInput, "The body names %q. It takes model or thinking, with the new value.", name)
		}
	}
	switch len(names) {
	case 0:
		return core.Errorf(apicode.SettingInput, "The body names no setting. Give model or thinking, with the new value.")
	case 2:
		return core.Errorf(apicode.SettingInput, "The body names both model and thinking. Give one of them in each request.")
	}
	// The raw member, not the decoded field: the decoder keeps a string under a repeated name that is null.
	var value *string
	if err := json.Unmarshal(members[names[0]], &value); err != nil || value == nil || *value == "" {
		return core.Errorf(apicode.SettingInput, "The new value of %s is empty or null.", names[0])
	}
	*input = agentSettingInput{}
	if names[0] == agentstream.Thinking {
		input.Thinking = *value
	} else {
		input.Model = *value
	}
	return nil
}

func (agentSettingInput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	for _, name := range []string{agentstream.Model, agentstream.Thinking} {
		schema.Properties[name].TypeObject.WithMinLength(1)
	}
	closed := false
	schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &closed})
	schema.WithOneOf(
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{agentstream.Model}}},
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{agentstream.Thinking}}},
	)
	return nil
}

// setting names the setting that a valid input changes, and its new value.
func (input agentSettingInput) setting() (setting, value string) {
	if input.Thinking != "" {
		return agentstream.Thinking, input.Thinking
	}
	return agentstream.Model, input.Model
}

type agentSettingResponse struct {
	Setting string `json:"setting" enum:"model,thinking"`
	Value   string `json:"value"`
	Outcome string `json:"outcome" enum:"set,refused"`
	Reason  string `json:"reason,omitempty"`
}

const noSettingResponder = "no session is listening for the change"

func (s *Server) showsAgent(w http.ResponseWriter, r *http.Request, sessionID, unseen string) bool {
	seen, err := s.SeesAgent(r.Context(), sessionID)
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
	setting, value := core.V2Body[agentSettingInput](r).setting()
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

	answer := agentSettingResponse{Setting: setting, Value: value, Outcome: "set"}
	outcome, cause := "no_answer", ""
	var refused *agentstream.Refused
	switch {
	case err == nil, errors.As(err, &refused):
		if refused != nil {
			answer.Outcome, answer.Reason = "refused", refused.Reason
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
