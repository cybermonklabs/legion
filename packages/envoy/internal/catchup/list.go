package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	callLimit = 9 * time.Second
	faultWait = time.Minute

	buildRefused lists.Case = "build_refused"
)

var (
	errNoKnownEnd       = errors.New("the service does not know when its answering connection ends")
	errOtherConnections = errors.New("a connection on which the answer was judged is gone")
)

type judgedOn struct{ answer, store uint64 }

func (p *logins) connections() judgedOn {
	return judgedOn{answer: p.answer.connection(), store: p.store.connection()}
}

func (p *logins) stillOn(judged judgedOn) bool {
	return judged.answer != 0 && judged.store != 0 && p.connections() == judged
}

type sessionCalls interface {
	List(ctx context.Context, conn *nats.Conn, caller calls.Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error)
	Mail(ctx context.Context, conn *nats.Conn, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error)
	Receipt(ctx context.Context, conn *nats.Conn, caller calls.Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error)
	Refuse(ctx context.Context, conn *nats.Conn, caller calls.Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error)
	ReadPage(ctx context.Context, conn *nats.Conn, searcher calls.Searcher, caller calls.Caller, request native.SessionReadRequest) (calls.StoredPage, search.Cleanup, error)
	ReadOne(ctx context.Context, conn *nats.Conn, caller calls.Caller, asked native.SessionReadOne) (calls.StoredOne, error)
	MailStands(ctx context.Context, conn *nats.Conn, session string) (native.HeartbeatMail, error)
}

type servedCall struct {
	verb   string
	limit  time.Duration
	places chan struct{}
	serve  func(ctx context.Context, p *logins, msg *nats.Msg) (outcome string)
}

func (s *Service) servedCalls() []servedCall {
	return []servedCall{
		{native.SessionCallVerbList, callLimit, make(chan struct{}, 2048), s.serveList},
		{native.SessionCallVerbMail, callLimit, make(chan struct{}, 2048), s.serveMail},
		{native.SessionCallVerbReceipt, callLimit, make(chan struct{}, 2048), s.serveReceipt},
		{native.SessionCallVerbRefuse, callLimit, make(chan struct{}, 256), s.serveRefuse},
		{native.SessionCallVerbRead, readLimit, make(chan struct{}, 256), s.serveRead},
	}
}

func callPrefix(verb string) string { return native.CatchupPrefix + verb + ".session." }

func (s *Service) subscribeCalls(p *logins) error {
	for _, call := range s.served {
		sub, err := p.answer.QueueSubscribe(callPrefix(call.verb)+"*.*", natsgrant.CatchupQueue, func(msg *nats.Msg) { s.takeCall(p, call, msg) })
		if err != nil {
			return fmt.Errorf("subscribe to the calls of %s: %w", call.verb, err)
		}
		if err := sub.SetPendingLimits(requestsAtOnce, pendingBytes); err != nil {
			return fmt.Errorf("bound the waiting calls of %s: %w", call.verb, err)
		}
		p.calls = append(p.calls, sub)
	}
	return nil
}

func refusedCall(err error) (verb string) {
	_, subject, _ := strings.Cut(err.Error(), `Subscription to "`+native.CatchupPrefix)
	if verb, _, _ = strings.Cut(subject, "."); verb == native.HeartbeatVerb {
		return ""
	}
	return verb
}

func refusesHeartbeats(err error) bool {
	return refusesSubscription(err) && refusesQueue(err) && refusedCall(err) == ""
}

func (s *Service) takeCall(p *logins, call servedCall, msg *nats.Msg) {
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), call.limit)
	s.countDroppedCalls(p, msg.Sub)
	call.places <- struct{}{}
	p.underWay.Go(func() {
		defer cancel()
		defer func() { <-call.places }()
		s.series.countCall(call.verb, call.serve(ctx, p, msg))
	})
}

type callForm[Request, Result any] struct {
	verb       string
	givesTexts bool
	decode     func(raw []byte) (Request, error)
	id         func(Request) string
	check      func(calls.Caller, Request) error
	carryOut   func(context.Context, calls.Caller, Request) (Result, error)
	encode     func(native.SessionCallAnswer[Result]) ([]byte, error)
	outcome    func(Result) string
}

func serveCall[Request, Result any](ctx context.Context, s *Service, p *logins, msg *nats.Msg, form callForm[Request, Result]) (outcome string) {
	judged := p.connections()
	caller, replies, unstated := callerOf(msg, form.verb)
	var request Request
	err := errors.New("its subject names no session and context")
	if replies != "" {
		request, err = form.decode(msg.Data)
	}
	if err == nil && form.check != nil {
		err = form.check(caller, request)
	}
	answer := native.SessionCallAnswer[Result]{RequestID: form.id(request)}
	switch {
	case err != nil:
		s.sayAtTimes("bad_request", "catch-up refuses a call", "call", form.verb, "session", caller.Session, "error", err)
		if answer.RequestID == "" {
			return outcomeNoRequestID
		}
		answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}
		outcome = answer.Refusal.Code
	case unstated != nil:
		s.sayAtTimes("rights", "catch-up cannot go by the rights that a call states", "call", form.verb, "session", caller.Session, "error", unstated)
		answer.Refusal = askAgain(faultWait, false)
		outcome = answer.Refusal.Code
	default:
		var result Result
		if err = s.askGate(ctx, p); err == nil {
			result, err = unlessEnded(ctx, func() (none Result, err error) {
				if form.givesTexts && !s.knowsEnd(ctx, p.answer, judged.answer) {
					return none, errNoKnownEnd
				}
				return form.carryOut(ctx, caller, request)
			}, nil)
		}
		if err != nil {
			answer.Refusal, outcome = refusalOf(form.verb, err)
		} else {
			answer.Result, outcome = &result, form.outcome(result)
		}
	}
	reply := replies + "." + answer.RequestID
	body, err := form.encode(answer)
	switch {
	case err != nil:
		s.sayAtTimes("bad_answer", "catch-up has made an answer of no valid form", "call", form.verb, "session", caller.Session, "error", err)
	case answer.Result != nil && form.givesTexts && !p.stillOn(judged):
		err = errOtherConnections
	case p.answer.Publish(reply, body) != nil:
		return outcomeNotSent
	default:
		return outcome
	}
	answer.Result, answer.Refusal = nil, askAgain(calls.Wait(err))
	if body, err = form.encode(answer); err == nil {
		_ = p.answer.Publish(reply, body)
	}
	return outcomeNotSent
}

func askAgain(after time.Duration, gapsFull bool) *native.SessionCallRefusal {
	return &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: uint64(after.Milliseconds()), GapsFull: gapsFull}
}

func refusalOf(verb string, err error) (refusal *native.SessionCallRefusal, outcome string) {
	if refused := (*calls.Refused)(nil); errors.As(err, &refused) {
		return &native.SessionCallRefusal{Code: refused.Code, MailboxID: refused.MailboxID}, refused.Code
	}
	refusal = askAgain(calls.Wait(err))
	switch {
	case errors.Is(err, errNoKnownEnd):
		return refusal, outcomeNoKnownEnd
	case errors.Is(err, calls.ErrPlaceTooHigh):
		return refusal, outcomeTooHigh
	case errors.Is(err, search.ErrBusy), errors.Is(err, calls.ErrBusy):
		return refusal, outcomeBusy
	case refusal.GapsFull && verb != native.SessionCallVerbList:
		return refusal, outcomeGapsFull
	}
	return refusal, refusal.Code
}

func (s *Service) serveList(ctx context.Context, p *logins, msg *nats.Msg) (outcome string) {
	return serveCall(ctx, s, p, msg, callForm[native.SessionListRequest, native.SessionListResult]{
		verb:   native.SessionCallVerbList,
		decode: native.DecodeSessionListRequest,
		id:     func(request native.SessionListRequest) string { return request.RequestID },
		check: func(caller calls.Caller, request native.SessionListRequest) error {
			if request.Presence != nil && request.Presence.SessionID != caller.Session {
				return errors.New("its presence is not of the session of its subject")
			}
			return nil
		},
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionListRequest) (native.SessionListResult, error) {
			return s.calls.List(ctx, p.store.Conn, caller, request, func(ctx context.Context) error {
				return s.writeSignIn(ctx, p, caller.Session, *request.Presence)
			})
		},
		encode:  native.EncodeSessionListAnswer,
		outcome: func(result native.SessionListResult) string { return result.Status },
	})
}

func callerOf(msg *nats.Msg, verb string) (caller calls.Caller, replies string, err error) {
	caller.Session, caller.ContextID, _ = strings.Cut(strings.TrimPrefix(msg.Subject, callPrefix(verb)), ".")
	if replies, err = native.SessionServiceReplyPrefix(caller.Session, caller.ContextID); err != nil {
		return caller, "", err
	}
	stated := msg.Header.Values(rolecaller.AuthorityHeader)
	if len(stated) != 1 {
		return caller, replies, fmt.Errorf("it has %d headers of the rights, not one", len(stated))
	}
	authority, err := native.DecodeRoleRequestAuthority([]byte(stated[0]))
	if err != nil {
		return caller, replies, errors.New("its header of the rights cannot be read")
	}
	verified, err := native.ValidateRoleAuthority(native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: caller.Session, ContextID: caller.ContextID}, authority, nil)
	if err != nil {
		return caller, replies, errors.New("its header of the rights does not give the context of its subject")
	}
	caller.Scope = verified.Scope
	return caller, replies, nil
}

func (s *Service) writeSignIn(ctx context.Context, p *logins, session string, record native.Presence) error {
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, storeTimeout)
	defer cancel()
	place, err := s.requestPlaces.TakeWrite(ctx)
	if err != nil {
		return err
	}
	defer place.Release()
	began := time.Now()
	defer func() { s.series.writes.Observe(time.Since(began).Seconds()) }()
	_, err = presence.Write(ctx, p.store.Conn, session, record)
	return err
}

func (s *Service) askGate(ctx context.Context, p *logins) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := p.serving(ctx)
	s.gateSays(err)
	return err
}

func (s *Service) gateSays(err error) {
	why := ""
	switch {
	case errors.Is(err, natsversion.ErrHubUnread):
		why = natsversion.ErrHubUnread.Error()
	case err != nil:
		why = err.Error()
	}
	s.mu.Lock()
	told := why == s.refusal
	s.refusal = why
	s.mu.Unlock()
	if err == nil {
		return
	}
	s.series.cases.Inc(string(buildRefused))
	if !told {
		s.logger.Error("catch-up has found what an operator has to know", "case", string(buildRefused), "error", err)
	}
}

func (s *Service) found(c lists.Case, session string) {
	s.series.cases.Inc(string(c))
	s.sayAtTimes(string(c), "catch-up has found what an operator has to know", "case", string(c), "session", session)
}

func (s *Service) sayAtTimes(kind, line string, about ...any) {
	now := s.clock.Now()
	s.mu.Lock()
	last, before := s.said[kind]
	if before && now.Sub(last.at) < sayEvery {
		last.leftOut++
		s.said[kind] = last
		s.mu.Unlock()
		return
	}
	s.said[kind] = said{at: now}
	s.mu.Unlock()
	if last.leftOut > 0 {
		about = append(about, "left_out", last.leftOut)
	}
	s.logger.Error(line, about...)
}

func (s *Service) countDroppedCalls(p *logins, sub *nats.Subscription) {
	dropped, err := sub.Dropped()
	if err != nil {
		return
	}
	p.mu.Lock()
	more := dropped - p.dropped[sub]
	p.dropped[sub] = max(p.dropped[sub], dropped)
	p.mu.Unlock()
	if more <= 0 {
		return
	}
	s.series.callsDropped.Add(int64(more))
	s.sayAtTimes("calls_dropped", "catch-up could not take calls as fast as they came", "dropped", more)
}
