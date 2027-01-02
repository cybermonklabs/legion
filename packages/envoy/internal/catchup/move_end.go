package catchup

import (
	"context"
	"errors"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	verbMoveEnd = "move_end"

	moveEndsAtOnce = 20
)

func (s *Service) serveMoveEnd(ctx context.Context, p *logins, msg *nats.Msg) (outcome string, cause lists.Cause) {
	session := strings.TrimPrefix(msg.Subject, native.CatchupMoveEndPrefix)
	refuses := func(err error) {
		s.sayAtTimes("bad_request", "catch-up refuses a call", "call", verbMoveEnd, "session", session, "error", err)
	}
	if !strings.HasPrefix(msg.Reply, natsgrant.CatchupSessionMoveInbox+".") {
		refuses(errors.New("its reply address is not one of the move tool's"))
		return outcomeNoReplyAddress, ""
	}
	request, err := native.DecodeMoveEndRequest(msg.Data)
	if err == nil && !native.ValidNativeSessionID(session) {
		err = errors.New("its subject names no session")
	}
	answer := native.SessionCallAnswer[native.MoveEndResult]{RequestID: request.RequestID}
	if err != nil {
		refuses(err)
		if answer.RequestID == "" {
			return outcomeNoRequestID, ""
		}
		answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}
		outcome = answer.Refusal.Code
	} else if result, err := s.endByMove(ctx, p, session, request); err != nil {
		answer.Refusal, outcome, cause = refusalOf(ctx, err)
	} else {
		answer.Result, outcome = &result, result.Status
	}
	body, err := native.EncodeMoveEndAnswer(answer)
	if err != nil {
		s.sayAtTimes("bad_answer", "catch-up has made an answer of no valid form", "call", verbMoveEnd, "session", session, "error", err)
		answer.Result, answer.Refusal = nil, askAgain(calls.Wait(err))
		if body, err = native.EncodeMoveEndAnswer(answer); err == nil {
			_ = p.answer.Publish(msg.Reply, body)
		}
		return outcomeNotSent, ""
	}
	if p.answer.Publish(msg.Reply, body) != nil {
		return outcomeNotSent, ""
	}
	return outcome, cause
}

func (s *Service) endByMove(ctx context.Context, p *logins, session string, request native.MoveEndRequest) (native.MoveEndResult, error) {
	if err := s.askGate(ctx, p); err != nil {
		return native.MoveEndResult{}, err
	}
	return unlessEnded(ctx, func() (native.MoveEndResult, error) { return s.calls.EndByMove(ctx, p.conns(), session, request) }, nil)
}
