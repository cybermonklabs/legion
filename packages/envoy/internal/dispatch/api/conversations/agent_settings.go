package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const takeBackTurn = "take_back_turn"

// agentChangeInput is one change of an agent: it holds exactly one of model and thinking, with the new value, and
// take_back_turn.
type agentChangeInput struct {
	Model        string              `json:"model,omitempty"`
	Thinking     string              `json:"thinking,omitempty"`
	TakeBackTurn *agentTakeBackInput `json:"take_back_turn,omitempty"`
}

var _ routing.JSONBodyValidator = (*agentChangeInput)(nil)

func (input *agentChangeInput) ValidateJSONBody(body []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return core.InvalidJSONBody(err)
	}
	names := slices.Sorted(maps.Keys(members))
	for _, name := range names {
		if name != agentstream.Model && name != agentstream.Thinking && name != takeBackTurn {
			return core.Errorf(apicode.InvalidBody, "The body names %q. It takes model or thinking, with the new value, or take_back_turn.", name)
		}
	}
	switch len(names) {
	case 0:
		return core.Errorf(apicode.InvalidBody, "The body names no change. Give model or thinking, with the new value, or take_back_turn.")
	case 1:
	default:
		return core.Errorf(apicode.InvalidBody, "The body names more than one change: %s. Give one of them in each request.", strings.Join(names, ", "))
	}
	*input = agentChangeInput{}
	if names[0] == takeBackTurn {
		place, err := readTakeBack(members[takeBackTurn])
		input.TakeBackTurn = place
		return err
	}
	// The raw member, not the decoded field: the decoder keeps a string under a repeated name that is null.
	var value *string
	if err := json.Unmarshal(members[names[0]], &value); err != nil || value == nil || *value == "" {
		return core.Errorf(apicode.InvalidBody, "The new value of %s is empty or null.", names[0])
	}
	if names[0] == agentstream.Thinking {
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
	schema.WithOneOf(
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{agentstream.Model}}},
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{agentstream.Thinking}}},
		jsonschema.SchemaOrBool{TypeObject: &jsonschema.Schema{Required: []string{takeBackTurn}}},
	)
	return nil
}

// setting names the setting that a valid input changes, and its new value.
func (input agentChangeInput) setting() (setting, value string) {
	if input.Thinking != "" {
		return agentstream.Thinking, input.Thinking
	}
	return agentstream.Model, input.Model
}

// changeAgent makes the one change that the body names. Each change has a handler of its own, which checks its
// caller itself.
func (s *Server) changeAgent(w http.ResponseWriter, r *http.Request) {
	if core.V2Body[agentChangeInput](r).TakeBackTurn != nil {
		s.takeBackAgentTurn(w, r)
		return
	}
	s.changeAgentSetting(w, r)
}

type agentSettingResponse struct {
	Setting string `json:"setting" enum:"model,thinking"`
	Value   string `json:"value"`
	Outcome string `json:"outcome" enum:"set,refused"`
	Reason  string `json:"reason,omitempty"`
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
	outcome, cause := s.writeAgentAnswer(ctx, w, r, sessionID, err, "set", func(outcome, reason string) any {
		return agentSettingResponse{Setting: setting, Value: value, Outcome: outcome, Reason: reason}
	}, "the session did not answer the change in time. The setting may still change.")
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent setting", actor, sessionID, outcome, cause, elapsed,
			slog.String("setting", setting))
	})
}

// writeAgentAnswer answers the agent's answer to a change, and gives the outcome and the cause for the log. After
// the wait, the caller must still see the agent.
func (s *Server) writeAgentAnswer(ctx context.Context, w http.ResponseWriter, r *http.Request, sessionID string, err error, done string, answer func(outcome, reason string) any, late string) (outcome, cause string) {
	var refused *agentstream.Refused
	switch {
	case err == nil, errors.As(err, &refused):
		outcome, reason := done, ""
		if refused != nil {
			outcome, reason = "refused", refused.Reason
		}
		conversationkit.PartialWriteRecipients(r.Context())
		s.answerIfSeen(ctx, w, r, sessionID, noSettingResponder, func() { core.WriteJSON(w, http.StatusOK, answer(outcome, reason)) })
		return outcome, ""
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		writeAgentInterruptNoAnswer(w, r, noSettingResponder, cause)
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		core.OutsideWriteMayStand(ctx)
		s.answerIfSeen(ctx, w, r, sessionID, noSettingResponder, func() { writeAgentInterruptNoAnswer(w, r, late, cause) })
	case errors.Is(err, agentstream.ErrTooManyViews):
		cause = "too_many_views"
		core.WriteError(w, r, apicode.StreamUnavailable, core.TooManyAgentViews)
	default:
		cause = "transport"
		core.WriteError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request the change")
	}
	return "no_answer", cause
}
