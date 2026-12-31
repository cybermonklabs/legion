package conversations

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const takeBackWait = 25 * time.Second

type agentRewindInput struct {
	Cursor string `json:"cursor" required:"true"`
	Seq    int64  `json:"seq" required:"true"`
}

type agentRewindResponse struct {
	Outcome string `json:"outcome" enum:"taken_back,refused"`
	Reason  string `json:"reason,omitempty"`
}

func (s *Server) createAgentRewind(w http.ResponseWriter, r *http.Request) {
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
	input := core.V2Body[agentRewindInput](r)
	if input.Cursor == "" || len(input.Cursor) > contracts.AgentStreamHistoryCursorBytes || input.Seq < 1 {
		core.WriteError(w, r, apicode.RewindInput, "cursor must be the takeBackCursor of a message, and seq must be the highest that the live view has")
		return
	}
	if s.Deps.AgentStream == nil {
		core.WriteError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}

	ctx := core.OutlivingTheClient(r)
	wait, cancel := clock.WithTimeout(ctx, takeBackWait)
	defer cancel()
	err := s.Deps.AgentStream.TakeBack(wait, sessionID, input.Cursor, input.Seq, agentWriter(actor))
	elapsed := clock.Now().Sub(started)
	outcome, cause := writeAgentAnswer(w, r, err, "taken_back", func(outcome, reason string) any {
		return agentRewindResponse{Outcome: outcome, Reason: reason}
	}, "the session did not answer in time. The message may still be taken back.")
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent message taken back", actor, sessionID, outcome, cause, elapsed, slog.Int64("seq", input.Seq))
	})
}
