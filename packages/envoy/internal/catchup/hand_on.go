package catchup

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	handedOnFor    = 5 * time.Second
	wordWithin     = 200 * time.Millisecond
	handedOnAtOnce = 2048
	wordAnswered   = "answered"
	headerLeft     = "Envoy-Catchup-Left-Ms"
)

var (
	errAnswered   = errors.New("the replica that reads old mail has answered")
	errNoTimeLeft = errors.New("no time was left to ask the replica that reads old mail")
	oldMailPrefix = strings.TrimSuffix(natsgrant.CatchupOldMail, "*.*")
)

func refusesHandOn(err error) bool {
	subject, refused := bus.RefusedPublishSubject(err)
	if !refused {
		subject, _ = bus.RefusedSubscriptionSubject(err)
	}
	return strings.HasPrefix(subject, oldMailPrefix)
}

func (s *Service) handsOn(ctx context.Context, p *logins, msg *nats.Msg, caller calls.Caller, page native.SessionMailPage) (native.SessionMailPage, error) {
	ends, _ := ctx.Deadline()
	left := min(time.Until(ends), mailWithin) - wordWithin
	if left < leftToAnswer {
		return comesSoon(page), nil
	}
	again, err := s.asksTheReader(ctx, p, left, &nats.Msg{
		Subject: oldMailPrefix + caller.Session + "." + caller.ContextID, Data: msg.Data,
		Header: nats.Header{
			rolecaller.AuthorityHeader: msg.Header.Values(rolecaller.AuthorityHeader),
			headerLeft:                 {strconv.FormatInt(left.Milliseconds(), 10)},
		},
	})
	switch {
	case err != nil:
		s.oldMailSilent(fmt.Errorf("ask the replica that reads old mail: %w", err))
		if errors.Is(err, context.DeadlineExceeded) && p.answer.refusedHandOn.Load() != p.answer.connection() {
			return comesSoon(page), nil
		}
	case again == 0:
		return page, errAnswered
	case page.RetryAfterMs != 0:
		page.RetryAfterMs = again
	}
	return page, nil
}

func comesSoon(page native.SessionMailPage) native.SessionMailPage {
	if page.RetryAfterMs != 0 {
		after, _ := calls.Wait(calls.Soon(errNoTimeLeft))
		page.RetryAfterMs = uint64(after.Milliseconds())
	}
	return page
}

func (s *Service) asksTheReader(ctx context.Context, p *logins, within time.Duration, question *nats.Msg) (again uint64, err error) {
	if connection := p.answer.connection(); connection == 0 || p.answer.refusedHandOn.Load() == connection {
		return 0, nats.ErrPermissionViolation
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, within)
	defer cancel()
	word, err := p.answer.RequestMsgWithContext(ctx, question)
	if err != nil {
		return 0, natsconn.ConnectionError(err)
	}
	if string(word.Data) == wordAnswered {
		return 0, nil
	}
	if again, err = strconv.ParseUint(string(word.Data), 10, 32); err != nil || again == 0 {
		return 0, errors.New("its answer is no word of it")
	}
	return again, nil
}

func (s *Service) takesHandedOn(p *logins) (stop func(), err error) {
	sub, err := p.answer.Subscribe(natsgrant.CatchupOldMail, func(msg *nats.Msg) {
		left := leftOf(msg)
		s.inLine(p, s.handedOn, left, left-leftToAnswer, msg.Size(), func(ctx context.Context) {
			word := wordAnswered
			if again := s.answersFor(ctx, p, msg); again != 0 {
				word = strconv.FormatInt(again.Milliseconds(), 10)
			}
			_ = msg.Respond([]byte(word))
		})
	})
	if err != nil {
		return nil, fmt.Errorf("subscribe to the questions for old mail: %w", err)
	}
	if err := sub.SetPendingLimits(requestsAtOnce, pendingBytes); err != nil {
		return nil, fmt.Errorf("bound the waiting questions for old mail: %w", err)
	}
	ended := make(chan struct{})
	sub.SetClosedHandler(func(string) { close(ended) })
	return func() {
		if sub.Unsubscribe() == nil {
			<-ended
		}
	}, nil
}

func leftOf(question *nats.Msg) time.Duration {
	ms, err := strconv.ParseUint(question.Header.Get(headerLeft), 10, 32)
	if err != nil {
		return handedOnFor
	}
	return min(time.Duration(ms)*time.Millisecond, handedOnFor)
}

func (s *Service) answersFor(ctx context.Context, p *logins, msg *nats.Msg) (again time.Duration) {
	on := &judging{p: p}
	caller, request, reply, err := handedOnIn(msg)
	if err != nil {
		s.sayAtTimes("handed_on", "catch-up refuses a question that another replica hands on", "session", caller.Session, "error", err)
		again, _ = calls.Wait(err)
		return again
	}
	page, err := unlessEnded(ctx, func() (native.SessionMailPage, error) {
		if err := on.begin(ctx); err != nil {
			return native.SessionMailPage{}, err
		}
		if err := s.askGate(ctx, p); err != nil {
			return native.SessionMailPage{}, err
		}
		return s.readMail(ctx, on, caller, request)
	}, nil)
	if err == nil && page.RetryAfterMs != 0 && !calls.Gives(page) {
		return time.Duration(page.RetryAfterMs) * time.Millisecond
	}
	if err == nil {
		var text []byte
		if text, err = native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: request.RequestID, Result: &page}); err == nil {
			if s.sendText(p, reply, text, on.judged) {
				return 0
			}
			err = on.explain(ctx, errNotSent)
		}
	}
	again, _ = calls.Wait(soonInACrowd(ctx, err))
	return again
}

func handedOnIn(msg *nats.Msg) (caller calls.Caller, request native.SessionMailRequest, reply string, err error) {
	asked := &nats.Msg{Subject: callPrefix(native.SessionCallVerbMail) + strings.TrimPrefix(msg.Subject, oldMailPrefix), Header: msg.Header}
	caller, replies, err := callerOf(asked, native.SessionCallVerbMail)
	if err != nil {
		return caller, request, "", err
	}
	if request, err = native.DecodeSessionMailRequest(msg.Data); err != nil {
		return caller, request, "", err
	}
	return caller, request, replies + "." + request.RequestID, nil
}
