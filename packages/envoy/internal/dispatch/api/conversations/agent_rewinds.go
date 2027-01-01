package conversations

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if !s.showsAgent(w, r, sessionID, noSettingResponder) {
		return
	}

	ctx := core.OutlivingTheClient(r)
	wait, cancel := clock.WithTimeout(ctx, takeBackWait)
	defer cancel()
	press := s.readPressTime(ctx, started.Add(takeBackWait))
	gone, err := s.Deps.AgentStream.TakeBack(wait, sessionID, input.Cursor, input.Seq, agentWriter(actor))
	elapsed := clock.Now().Sub(started)
	recorded, recordErr := s.recordTakenBack(ctx, actor, sessionID, gone, press)
	outcome, cause := s.writeAgentAnswer(ctx, w, r, sessionID, err, "taken_back", func(outcome, reason string) any {
		if recordErr != nil {
			reason = "Dispatch could not mark the messages that left the conversation as withdrawn."
		}
		return agentRewindResponse{Outcome: outcome, Reason: reason}
	}, "the session did not answer in time. The message may still be taken back.")
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent message taken back", actor, sessionID, outcome, cause, elapsed, slog.Int64("seq", input.Seq), slog.Int("messages_recorded", recorded), slog.Any("record_error", recordErr))
	})
}

func (s *Server) recordTakenBack(ctx context.Context, actor model.Actor, sessionID string, gone []string, press *PressTime) (int, error) {
	write, cancel := s.Clock().WithTimeout(store.WithoutTurnRequest(ctx), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
	defer cancel()
	_, counts, err := s.recordWithdrawals(write, actor, sessionID, "", gone, press)
	return counts.recorded, err
}
