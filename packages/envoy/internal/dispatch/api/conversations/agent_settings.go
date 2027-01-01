package conversations

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
)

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
		return agentChangeResponse{Setting: setting, Value: value, Outcome: outcome, Reason: reason}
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
