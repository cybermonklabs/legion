package conversations

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const takeBackWait = 25 * time.Second

const noTakeBackResponder = "no session is listening for the take back"

type agentRewindInput struct {
	Cursor string `json:"cursor" required:"true"`
	Seq    int64  `json:"seq" required:"true"`
}

func (agentRewindInput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	schema.Properties["cursor"].TypeObject.WithMinLength(1).WithMaxLength(contracts.AgentStreamHistoryCursorBytes)
	schema.Properties["seq"].TypeObject.WithMinimum(1)
	closed := false
	schema.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &closed})
	return nil
}

var _ routing.JSONBodyValidator = (*agentRewindInput)(nil)

func (input *agentRewindInput) ValidateJSONBody(body []byte) error {
	if undeclared := core.UndeclaredMembers(input, body); len(undeclared) > 0 {
		return core.Errorf(apicode.InvalidInput, "The body names %q. It takes cursor and seq.", undeclared[0])
	}
	switch {
	case input.Cursor == "":
		return core.Errorf(apicode.InvalidInput, "cursor is the takeBackCursor of the message in the live view, and it is missing.")
	case len(input.Cursor) > contracts.AgentStreamHistoryCursorBytes:
		return core.Errorf(apicode.CapExceeded, "cursor is %d bytes, over its bound of %d bytes.", len(input.Cursor), contracts.AgentStreamHistoryCursorBytes)
	case input.Seq < 1:
		return core.Errorf(apicode.InvalidInput, "seq is the highest seq that your view has: a whole number from 1.")
	}
	return nil
}

type agentRewindResponse struct {
	Outcome string `json:"outcome" enum:"taken_back,refused"`
	Reason  string `json:"reason,omitempty"`
}

func (s *Server) createAgentRewind(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.InterruptRecovery]) {
	clock := s.Clock()
	started := clock.Now()
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	sessionID, ok := agentSessionUUIDAs(w, r, apicode.InvalidInput)
	if !ok {
		return
	}
	input := core.V2Body[agentRewindInput](r)
	if s.Deps.AgentStream == nil {
		core.WriteError(w, r, apicode.StreamUnavailable, "no agent stream relay is configured")
		return
	}
	if !s.showsAgent(w, r, sessionID, noTakeBackResponder) {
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
	gone, err := s.Deps.AgentStream.TakeBack(wait, sessionID, input.Cursor, input.Seq, agentWriter(actor))
	elapsed := clock.Now().Sub(started)

	answer := agentRewindResponse{Outcome: "taken_back"}
	outcome, cause := "no_answer", ""
	var recorded int
	var recordErr error
	var refused *agentstream.Refused
	switch {
	case err == nil, errors.As(err, &refused):
		core.OutsideWriteMayStand(ctx)
		conversationkit.PartialWriteRecipients(r.Context())
		if refused != nil {
			answer.Outcome, answer.Reason = "refused", refused.Reason
		} else if recorded, recordErr = s.recordTakenBack(ctx, recovery, actor, sessionID, gone, press); recordErr != nil {
			outcome = "taken_back"
			s.answerIfSeen(ctx, w, r, sessionID, noTakeBackResponder, func() { s.WriteHandlerError(w, r, recordErr) })
			break
		}
		outcome = answer.Outcome
		s.answerIfSeen(ctx, w, r, sessionID, noTakeBackResponder, func() { core.WriteJSON(w, http.StatusOK, answer) })
	case errors.Is(err, agentstream.ErrNoResponder):
		cause = "no_responder"
		s.answerIfSeen(ctx, w, r, sessionID, noTakeBackResponder, func() {
			writeAgentInterruptNoAnswer(w, r, noTakeBackResponder, cause)
		})
	case errors.Is(err, agentstream.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		cause = "timeout"
		core.OutsideWriteMayStand(ctx)
		s.answerIfSeen(ctx, w, r, sessionID, noTakeBackResponder, func() {
			writeAgentInterruptNoAnswer(w, r, "the session did not answer in time. The message may still be taken back.", cause)
		})
	default:
		cause = "transport"
		s.answerIfSeen(ctx, w, r, sessionID, noTakeBackResponder, func() {
			core.WriteError(w, r, apicode.StreamUnavailable, "the agent stream relay could not request the take back")
		})
	}
	logCtx := core.DetachedFrom(ctx)
	s.Detached.Go(func() {
		s.logAgentRequest(logCtx, "dispatch: agent message taken back", actor, sessionID, outcome, cause, elapsed,
			slog.Int64("seq", input.Seq), slog.Int("messages_recorded", recorded), slog.Any("record_error", recordErr))
	})
}

func (s *Server) recordTakenBack(ctx context.Context, recovery core.RecoveryHandle[core.InterruptRecovery], actor model.Actor, sessionID string, gone []string, press *PressTime) (int, error) {
	write, cancel := s.Clock().WithTimeout(store.WithoutTurnRequest(ctx), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
	defer cancel()
	ids := validWithdrawalIDs(gone)
	if err := s.keepWithdrawals(write, recovery, core.InterruptRecovery{Actor: actor, SessionID: sessionID, Withdrawn: ids}, press); err != nil {
		s.Log().Warn("dispatch: a take back's withdrawals were not kept for a retry", "session", sessionID, "error", docs.LoggedFault(err))
	}
	_, counts, err := s.recordWithdrawals(write, actor, sessionID, "", ids, press, false)
	return counts.recorded, err
}

func (s *Server) replayAgentRewind(w http.ResponseWriter, r *http.Request, point core.InterruptRecovery, _ []byte) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	conversationkit.PartialWriteRecipients(r.Context())
	press := &PressTime{done: make(chan struct{}), at: point.PressedAt}
	close(press.done)
	ctx := core.OutlivingTheClient(r)
	write, cancelWrite := s.Clock().WithTimeout(store.WithoutTurnRequest(ctx), (&apiaccess.Server{Server: s.Server}).KeyedRunLimit())
	defer cancelWrite()
	_, _, err := s.recordWithdrawals(write, point.Actor, point.SessionID, "", point.Withdrawn, press, true)
	s.answerIfSeen(ctx, w, r, point.SessionID, noTakeBackResponder, func() {
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, agentRewindResponse{Outcome: "taken_back"})
	})
}
