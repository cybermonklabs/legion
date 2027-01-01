package conversations

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const takeBackWait = 25 * time.Second

// takeBackAgentTurn asks the agent to take its conversation back from a message, under the caller rules of a
// message to the session: a person, who sees the agent.
func (s *Server) takeBackAgentTurn(w http.ResponseWriter, r *http.Request) {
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
	input := core.V2Body[agentChangeInput](r)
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
	gone, err := s.Deps.AgentStream.TakeBack(wait, sessionID, input.TakeBackTurn, input.Seq, agentWriter(actor))
	elapsed := clock.Now().Sub(started)
	recorded, recordErr := s.recordTakenBack(ctx, actor, sessionID, gone, press)
	outcome, cause := s.writeAgentAnswer(ctx, w, r, sessionID, err, "taken_back", func(outcome, reason string) any {
		if recordErr != nil {
			reason = "Dispatch could not mark the messages that left the conversation as withdrawn."
		}
		return agentChangeResponse{TakeBackTurn: input.TakeBackTurn, Outcome: outcome, Reason: reason}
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
