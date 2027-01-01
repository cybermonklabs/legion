package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const takeBackWait = 25 * time.Second

// agentTakeBackInput says from which message the agent takes its conversation back: the message's takeBackCursor in
// the live view, and the highest seq that the caller's live view has.
type agentTakeBackInput struct {
	Cursor string `json:"cursor" required:"true"`
	Seq    int64  `json:"seq" required:"true"`
}

func readTakeBack(body []byte) (*agentTakeBackInput, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || members == nil {
		return nil, core.Errorf(apicode.InvalidBody, "take_back_turn must be an object that holds cursor and seq.")
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if name != "cursor" && name != "seq" {
			return nil, core.Errorf(apicode.InvalidBody, "take_back_turn names %q. It holds cursor and seq.", name)
		}
	}
	var cursor *string
	if err := json.Unmarshal(members["cursor"], &cursor); err != nil || cursor == nil || *cursor == "" || len(*cursor) > contracts.AgentStreamHistoryCursorBytes {
		return nil, core.Errorf(apicode.InvalidBody, "cursor must be the takeBackCursor of a message in the live view.")
	}
	var seq *int64
	if err := json.Unmarshal(members["seq"], &seq); err != nil || seq == nil || *seq < 1 {
		return nil, core.Errorf(apicode.InvalidBody, "seq must be the highest seq that the live view has.")
	}
	return &agentTakeBackInput{Cursor: *cursor, Seq: *seq}, nil
}

func (agentTakeBackInput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Properties["cursor"].TypeObject.WithMinLength(1).WithMaxLength(contracts.AgentStreamHistoryCursorBytes)
	schema.Properties["seq"].TypeObject.WithMinimum(1)
	closed := false
	schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &closed})
	return nil
}

type agentTakeBackResponse struct {
	Outcome string `json:"outcome" enum:"taken_back,refused"`
	Reason  string `json:"reason,omitempty"`
}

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
	place := core.V2Body[agentChangeInput](r).TakeBackTurn
	if s.Deps.AgentStream == nil {
		core.WriteError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}
	if !s.showsAgent(w, r, sessionID, noSettingResponder) {
		return
	}

	ctx := core.OutlivingTheClient(r)
	if err := s.BeforeOutsideWrite(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	press, admitted := s.ReadPressTime(ctx, started.Add(takeBackWait))
	if !admitted {
		s.WriteHandlerError(w, r, core.ErrShuttingDown)
		return
	}
	wait, cancel := clock.WithTimeout(ctx, takeBackWait)
	defer cancel()
	gone, err := s.Deps.AgentStream.TakeBack(wait, sessionID, place.Cursor, place.Seq, agentWriter(actor))
	elapsed := clock.Now().Sub(started)
	if refusal := (*agentstream.Refused)(nil); err == nil || errors.As(err, &refusal) {
		// Also a session that refuses has stopped its turn first.
		core.OutsideWriteMayStand(ctx)
	}
	recorded, recordErr := s.recordTakenBack(ctx, actor, sessionID, gone, press)
	outcome, cause := s.writeAgentAnswer(ctx, w, r, sessionID, err, "taken_back", func(outcome, reason string) any {
		if recordErr != nil {
			reason = "Dispatch could not mark the messages that left the conversation as withdrawn."
		}
		return agentTakeBackResponse{Outcome: outcome, Reason: reason}
	}, "the session did not answer in time. The message may still be taken back.")
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent message taken back", actor, sessionID, outcome, cause, elapsed, slog.Int64("seq", place.Seq), slog.Int("messages_recorded", recorded), slog.Any("record_error", recordErr))
	})
}

func (s *Server) recordTakenBack(ctx context.Context, actor model.Actor, sessionID string, gone []string, press *PressTime) (int, error) {
	write, cancel := s.Clock().WithTimeout(store.WithoutTurnRequest(ctx), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
	defer cancel()
	_, counts, err := s.recordWithdrawals(write, actor, sessionID, "", gone, press)
	return counts.recorded, err
}
