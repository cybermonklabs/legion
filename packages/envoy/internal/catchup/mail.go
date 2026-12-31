package catchup

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) serveMail(ctx context.Context, p *logins, msg *nats.Msg) (outcome string) {
	return serveCall(ctx, s, p, msg, callForm[native.SessionMailRequest, native.SessionMailPage]{
		verb:       native.SessionCallVerbMail,
		givesTexts: true,
		decode:     native.DecodeSessionMailRequest,
		id:         func(request native.SessionMailRequest) string { return request.RequestID },
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
			return s.calls.Mail(ctx, p.store.Conn, caller, request)
		},
		encode:  native.EncodeSessionMailAnswer,
		outcome: pageOutcome,
	})
}

func pageOutcome(page native.SessionMailPage) string {
	switch wait := time.Duration(page.RetryAfterMs) * time.Millisecond; {
	case page.GapsFull:
		return outcomeGapsFull
	case wait == 0:
		return outcomePage
	case wait < calls.RetryMin:
		return outcomePageWaitsForRow
	}
	return outcomePageWaitsForOld
}
