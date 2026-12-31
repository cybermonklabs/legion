package catchup

import (
	"context"
	"encoding/json"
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
	handedOnAtOnce = 2048
	wordAnswered   = "answered"
)

var (
	errAnswered   = errors.New("the replica that reads old mail has answered")
	oldMailPrefix = strings.TrimSuffix(natsgrant.CatchupOldMail, "*.*")
)

type handedOn struct {
	Request json.RawMessage `json:"request"`
	Reply   string          `json:"reply"`
}

func refusesHandOn(err error) bool {
	subject, refused := bus.RefusedPublishSubject(err)
	if !refused {
		subject, _ = bus.RefusedSubscriptionSubject(err)
	}
	return strings.HasPrefix(subject, oldMailPrefix)
}

func (s *Service) handsOn(ctx context.Context, p *logins, msg *nats.Msg, caller calls.Caller, id string, page native.SessionMailPage) (native.SessionMailPage, error) {
	replies, err := native.SessionServiceReplyPrefix(caller.Session, caller.ContextID)
	if err != nil {
		return page, err
	}
	question, err := json.Marshal(handedOn{Request: msg.Data, Reply: replies + "." + id})
	if err != nil {
		return page, err
	}
	again, err := s.asksTheReader(ctx, p, &nats.Msg{
		Subject: oldMailPrefix + caller.Session + "." + caller.ContextID, Data: question,
		Header: nats.Header{rolecaller.AuthorityHeader: msg.Header.Values(rolecaller.AuthorityHeader)},
	})
	switch {
	case err != nil:
		s.oldMailSilent(fmt.Errorf("ask the replica that reads old mail: %w", err))
	case again == 0:
		return page, errAnswered
	case page.RetryAfterMs != 0:
		page.RetryAfterMs = again
	}
	return page, nil
}

func (s *Service) asksTheReader(ctx context.Context, p *logins, question *nats.Msg) (again uint64, err error) {
	if connection := p.answer.connection(); connection == 0 || p.answer.refusedHandOn.Load() == connection {
		return 0, nats.ErrPermissionViolation
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, handedOnFor)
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
		ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), handedOnFor)
		s.handedOn <- struct{}{}
		p.underWay.Go(func() {
			defer cancel()
			defer func() { <-s.handedOn }()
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

func (s *Service) answersFor(ctx context.Context, p *logins, msg *nats.Msg) (again time.Duration) {
	judged := p.connections()
	caller, request, reply, err := handedOnIn(msg)
	if err != nil {
		s.sayAtTimes("handed_on", "catch-up refuses a question that another replica hands on", "session", caller.Session, "error", err)
		again, _ = calls.Wait(err)
		return again
	}
	page, err := unlessEnded(ctx, func() (native.SessionMailPage, error) {
		if err := s.askGate(ctx, p); err != nil {
			return native.SessionMailPage{}, err
		}
		if !s.knowsEnd(ctx, p.answer, judged.answer) {
			return native.SessionMailPage{}, errNoKnownEnd
		}
		return s.calls.Mail(ctx, p.store.Conn, caller, request)
	}, nil)
	if err == nil && page.RetryAfterMs != 0 && !calls.Gives(page) {
		return time.Duration(page.RetryAfterMs) * time.Millisecond
	}
	if err == nil {
		var text []byte
		if text, err = native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: request.RequestID, Result: &page}); err == nil && s.sendText(p, reply, text, judged) {
			return 0
		}
	}
	again, _ = calls.Wait(err)
	return again
}

func handedOnIn(msg *nats.Msg) (caller calls.Caller, request native.SessionMailRequest, reply string, err error) {
	asked := &nats.Msg{Subject: callPrefix(native.SessionCallVerbMail) + strings.TrimPrefix(msg.Subject, oldMailPrefix), Header: msg.Header}
	caller, replies, err := callerOf(asked, native.SessionCallVerbMail)
	if err != nil {
		return caller, request, "", err
	}
	var question handedOn
	if err := json.Unmarshal(msg.Data, &question); err != nil {
		return caller, request, "", fmt.Errorf("its form is wrong: %w", err)
	}
	if request, err = native.DecodeSessionMailRequest(question.Request); err != nil {
		return caller, request, "", err
	}
	if question.Reply != replies+"."+request.RequestID {
		return caller, request, "", errors.New("its reply address is not the one of its session's request")
	}
	return caller, request, question.Reply, nil
}
