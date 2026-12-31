package conversations

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type agentSettingInput struct {
	Setting string `json:"setting" required:"true" enum:"model,thinking"`
	Value   string `json:"value" required:"true"`
}

type agentSettingResponse struct {
	Setting string `json:"setting" enum:"model,thinking"`
	Value   string `json:"value"`
	Outcome string `json:"outcome" enum:"set,refused"`
	Reason  string `json:"reason,omitempty"`
}

const noSettingResponder = "no session is listening for the change"

func (s *Server) showsAgent(w http.ResponseWriter, r *http.Request, sessionID, unseen string) bool {
	seen, err := s.seesAgent(r.Context(), sessionID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !seen {
		writeAgentInterruptNoAnswer(w, r, unseen, "no_responder")
	}
	return seen
}

// RefusesRepeat is whether the caller no longer sees the agent of the path. Then it has answered as for an agent that
// nobody knows.
func (s *Server) RefusesRepeat(w http.ResponseWriter, r *http.Request) bool {
	seen, err := s.seesAgent(r.Context(), r.PathValue("session_id"))
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case !seen:
		unseen := noSettingResponder
		if strings.HasSuffix(r.URL.Path, "/interrupts") {
			unseen = noStopResponder
		}
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		writeAgentInterruptNoAnswer(w, r, unseen, "no_responder")
	}
	return err != nil || !seen
}

func (s *Server) createAgentSetting(w http.ResponseWriter, r *http.Request) {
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
	input := core.V2Body[agentSettingInput](r)
	if input.Setting != agentstream.Model && input.Setting != agentstream.Thinking || input.Value == "" {
		core.WriteError(w, r, apicode.SettingInput, "setting must be model or thinking, and value must not be empty")
		return
	}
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
	err := s.Deps.AgentStream.Set(wait, sessionID, input.Setting, input.Value, agentWriter(actor))
	elapsed := clock.Now().Sub(started)
	outcome, cause := writeAgentAnswer(w, r, err, "set", func(outcome, reason string) any {
		return agentSettingResponse{Setting: input.Setting, Value: input.Value, Outcome: outcome, Reason: reason}
	}, "the session did not answer the change in time. The setting may still change.")
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent setting", actor, sessionID, outcome, cause, elapsed,
			slog.String("setting", input.Setting))
	})
}

func writeAgentAnswer(w http.ResponseWriter, r *http.Request, err error, done string, answer func(outcome, reason string) any, late string) (outcome, cause string) {
	var refused *agentstream.Refused
	switch {
	case err == nil, errors.As(err, &refused):
		outcome, reason := done, ""
		if refused != nil {
			outcome, reason = "refused", refused.Reason
		}
		core.PartialWriteRecipients(r.Context())
		core.WriteJSON(w, http.StatusOK, answer(outcome, reason))
		return outcome, ""
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		writeAgentInterruptNoAnswer(w, r, noSettingResponder, cause)
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		writeAgentInterruptNoAnswer(w, r, late, cause)
	case errors.Is(err, agentstream.ErrTooManyViews):
		cause = "too_many_views"
		core.WriteError(w, r, apicode.StreamUnavailable, core.TooManyAgentViews)
	default:
		cause = "transport"
		core.WriteError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request the change")
	}
	return "no_answer", cause
}
