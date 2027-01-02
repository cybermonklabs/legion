package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errNoKnownEnd = errors.New("the service does not know when its answering connection ends")

type judgedOn struct{ answer, store, nativeStore uint64 }

func (p *logins) connections() judgedOn {
	return judgedOn{answer: p.answer.connection(), store: p.store.connection(), nativeStore: p.nativeStore.connection()}
}

func (s *Service) serveMail(ctx context.Context, p *logins, msg *nats.Msg) (outcome string, cause lists.Cause) {
	judged := p.connectionsUnlessEnded(ctx)
	return serveCall(ctx, s, p, msg, callForm[native.SessionMailRequest, native.SessionMailPage]{
		verb:   native.SessionCallVerbMail,
		decode: native.DecodeSessionMailRequest,
		id:     func(request native.SessionMailRequest) string { return request.RequestID },
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
			if !s.knowsEnd(ctx, p.answer, judged.answer) {
				return native.SessionMailPage{}, errNoKnownEnd
			}
			page, err := s.calls.Mail(ctx, p.conns(), caller, request)
			if errors.Is(err, calls.ErrElsewhere) {
				return s.handsOn(ctx, p, msg, caller, page)
			}
			return page, err
		},
		encode:  native.EncodeSessionMailAnswer,
		outcome: pageOutcome,
		send:    func(reply string, text []byte) bool { return s.sendText(p, reply, text, judged) },
	})
}

func (p *logins) connectionsUnlessEnded(ctx context.Context) judgedOn {
	judged, _ := unlessEnded(ctx, func() (judgedOn, error) { return p.connections(), nil }, nil)
	return judged
}

func (s *Service) sendText(p *logins, reply string, text []byte, judged judgedOn) bool {
	if judged.answer == 0 || judged.store == 0 || judged.nativeStore == 0 || p.connections() != judged {
		return false
	}
	return p.answer.Publish(reply, text) == nil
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
