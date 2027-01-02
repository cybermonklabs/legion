package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	errNoKnownEnd = errors.New("the service does not know when its answering connection ends")
	errNotSent    = errors.New("the connections of the page did not stand until it was out")
)

type judgedOn struct{ answer, store, nativeStore uint64 }

func (p *logins) connections() judgedOn {
	return judgedOn{answer: p.answer.connection(), store: p.store.connection(), nativeStore: p.nativeStore.connection()}
}

func (s *Service) serveMail(ctx context.Context, p *logins, msg *nats.Msg) (outcome string) {
	on := &judging{p: p}
	return serveCall(ctx, s, p, msg, callForm[native.SessionMailRequest, native.SessionMailPage]{
		verb:    native.SessionCallVerbMail,
		decode:  native.DecodeSessionMailRequest,
		id:      func(request native.SessionMailRequest) string { return request.RequestID },
		judging: on,
		soon:    true,
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
			page, err := s.readMail(ctx, on, caller, request)
			if errors.Is(err, calls.ErrElsewhere) {
				return s.handsOn(ctx, p, msg, caller, page)
			}
			return page, err
		},
		encode:  native.EncodeSessionMailAnswer,
		outcome: pageOutcome,
		send:    func(reply string, text []byte) bool { return s.sendText(p, reply, text, on.judged) },
	})
}

func (s *Service) readMail(ctx context.Context, on *judging, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
	if err := s.knowsEnd(ctx, on.p.answer, on.judged.answer); err != nil {
		return native.SessionMailPage{}, on.explain(ctx, err)
	}
	page, err := s.calls.Mail(ctx, on.p.conns(), caller, request)
	return page, on.explain(ctx, err)
}

type judging struct {
	p      *logins
	judged judgedOn
}

func (j *judging) begin(ctx context.Context) error {
	j.judged = j.p.connectionsUnlessEnded(ctx)
	if ctx.Err() != nil || j.judged.store != 0 && j.judged.nativeStore != 0 {
		return ctx.Err()
	}
	ends, _ := ctx.Deadline()
	waiting, end := context.WithDeadline(ctx, ends.Add(-leftToAnswer))
	defer end()
	for _, l := range []*login{j.p.store, j.p.nativeStore} {
		if _, _, err := bus.Bounded(waiting, l.Conn, func() (struct{}, error) { return struct{}{}, nil }); err != nil {
			return calls.Soon(err)
		}
	}
	j.judged = j.p.connectionsUnlessEnded(ctx)
	return nil
}

func (j *judging) explain(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	now, unread := unlessEnded(ctx, func() (judgedOn, error) { return j.p.connections(), nil }, nil)
	if unread != nil || now == j.judged {
		return err
	}
	return calls.Soon(err)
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
