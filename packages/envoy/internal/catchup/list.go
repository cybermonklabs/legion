package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	callLimit    = 9 * time.Second
	mailWithin   = 4500 * time.Millisecond
	leftToAnswer = 2 * time.Second
	turnWithin   = mailWithin - leftToAnswer
	turnsAtOnce  = 512
	faultWait    = time.Minute
)

type sessionCalls interface {
	Queue(ctx context.Context, conns stores.Conns, session string) (awaitGroup func(context.Context) error, err error)
	List(ctx context.Context, conns stores.Conns, caller calls.Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error)
	Mail(ctx context.Context, conns stores.Conns, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error)
	Receipt(ctx context.Context, conns stores.Conns, caller calls.Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error)
	Refuse(ctx context.Context, conns stores.Conns, caller calls.Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error)
	ReadPage(ctx context.Context, conns stores.Conns, searcher calls.Searcher, caller calls.Caller, request native.SessionReadRequest) (calls.StoredPage, search.Cleanup, error)
	ReadOne(ctx context.Context, conns stores.Conns, caller calls.Caller, asked native.SessionReadOneRequest) (calls.StoredOne, error)
	MailStands(ctx context.Context, conns stores.Conns, session string) (native.HeartbeatMail, *calls.Followed, error)
	FollowUp(ctx context.Context, conns stores.Conns, read *calls.Followed) error
	NamesStand(ctx context.Context, store *stores.Store, session string) error
	GoThrough(ctx context.Context, store *stores.Store, session string) error
	OldestOwed(ctx context.Context, conns stores.Conns, session string, programs []map[string]uint64) (*calls.Owed, error)
	Report(ctx context.Context, conns stores.Conns, session string, stopped lists.Case) (calls.Report, error)
	GiveAgain(ctx context.Context, conns stores.Conns, request calls.GiveAgainRequest) (calls.Given, error)
	SetPlace(ctx context.Context, conns stores.Conns, session string) (calls.PlaceSet, error)
	EndByMove(ctx context.Context, conns stores.Conns, session string, request native.MoveEndRequest) (native.MoveEndResult, error)
}

type servedCall struct {
	verb, subject string
	places        chan struct{}
	take          func(p *logins, msg *nats.Msg)
}

func (s *Service) servedCalls() []servedCall {
	ofSession := func(verb string, limit time.Duration, atOnce int, serve serves) servedCall {
		return s.inTurn(verb, callPrefix(verb)+"*.*", limit, make(chan struct{}, atOnce), serve)
	}
	asItComes := func(verb string, limit time.Duration, serve serves) servedCall {
		return s.inTime(verb, callPrefix(verb)+"*.*", limit, turnWithin, newTurns(turnsAtOnce), serve)
	}
	return append([]servedCall{
		{verb: native.SessionCallVerbList, subject: callPrefix(native.SessionCallVerbList) + "*.*", take: s.takeList},
		asItComes(native.SessionCallVerbMail, mailWithin, s.serveMail),
		asItComes(native.SessionCallVerbReceipt, callLimit, s.serveReceipt),
		ofSession(native.SessionCallVerbRefuse, callLimit, 256, s.serveRefuse),
		ofSession(native.SessionCallVerbRead, readLimit, 256, s.serveRead),
		s.inTime(verbMoveEnd, native.CatchupMoveEndPrefix+"*", callLimit, callLimit, newFewCalls(moveEndsAtOnce), s.serveMoveEnd),
	}, s.operatorCalls()...)
}

func callPrefix(verb string) string { return native.CatchupPrefix + verb + ".session." }

func (s *Service) subscribeCalls(p *logins) error {
	for _, call := range s.served {
		sub, err := p.answer.QueueSubscribe(call.subject, natsgrant.CatchupQueue, func(msg *nats.Msg) { call.take(p, msg) })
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
	subject, _ := bus.RefusedSubscriptionSubject(err)
	call, ours := strings.CutPrefix(subject, native.CatchupPrefix)
	if verb, _, _ = strings.Cut(call, "."); !ours || verb == native.HeartbeatVerb {
		return ""
	}
	return verb
}

func refusesHeartbeats(err error) bool {
	return refusesSubscription(err) && refusesQueue(err) && refusedCall(err) == ""
}

type serves func(ctx context.Context, p *logins, msg *nats.Msg) (outcome string)

func (s *Service) inTurn(verb, subject string, limit time.Duration, places chan struct{}, serve serves) servedCall {
	return servedCall{verb, subject, places, func(p *logins, msg *nats.Msg) {
		ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), limit)
		s.countDroppedCalls(p, msg.Sub)
		places <- struct{}{}
		p.underWay.Go(func() {
			defer cancel()
			defer func() { <-places }()
			s.series.countCall(verb, serve(ctx, p, msg))
		})
	}}
}

func (s *Service) inTime(verb, subject string, limit, waits time.Duration, turns *pool, serve serves) servedCall {
	return servedCall{verb, subject, turns.places, func(p *logins, msg *nats.Msg) {
		s.countDroppedCalls(p, msg.Sub)
		s.inLine(p, turns, limit, waits, msg.Size(), func(ctx context.Context) { s.series.countCall(verb, serve(ctx, p, msg)) })
	}}
}

func (s *Service) inLine(p *logins, turns *pool, limit, waits time.Duration, size int, serve func(context.Context)) {
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), limit)
	if !turns.enter(size) {
		cancel()
		serve(ctx)
		return
	}
	waiting, stop := s.clock.WithTimeout(ctx, waits)
	p.underWay.Go(func() {
		defer cancel()
		defer stop()
		defer turns.leave(size)
		release, err := turns.take(waiting)
		if err == nil {
			defer release()
			err = waiting.Err()
		}
		if err != nil {
			cancel()
		}
		serve(ctx)
	})
}

type callForm[Request, Result any] struct {
	verb        string
	decode      func(raw []byte) (Request, error)
	id          func(Request) string
	check       func(calls.Caller, Request) error
	noRoom      error
	judging     *judging
	soon        bool
	turn        func(calls.Caller, Request) (done func(), err error)
	carryOut    func(context.Context, calls.Caller, Request) (Result, error)
	encode      func(native.SessionCallAnswer[Result]) ([]byte, error)
	outcome     func(Result) string
	unavailable func(error) (outcome string)
	send        func(reply string, answer []byte) bool
}

func serveCall[Request, Result any](ctx context.Context, s *Service, p *logins, msg *nats.Msg, form callForm[Request, Result]) (outcome string) {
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
		err = unstated
		answer.Refusal = askAgain(faultWait, false)
		outcome = answer.Refusal.Code
	default:
		var result Result
		if err = form.noRoom; err == nil && form.judging != nil {
			err = form.judging.begin(ctx)
		}
		if err == nil {
			err = s.askGate(ctx, p)
		}
		if err == nil && form.turn != nil {
			var done func()
			if done, err = form.turn(caller, request); err == nil {
				defer done()
			}
		}
		if err == nil {
			result, err = unlessEnded(ctx, func() (Result, error) { return form.carryOut(ctx, caller, request) }, nil)
		}
		if errors.Is(err, errAnswered) {
			return outcomeHandedOn
		}
		if form.soon {
			err = soonInACrowd(ctx, err)
		}
		if err != nil {
			answer.Refusal, outcome = refusalOf(err)
		} else {
			answer.Result, outcome = &result, form.outcome(result)
		}
	}
	if outcome == native.SessionCallRefusalUnavailable && form.unavailable != nil {
		outcome = form.unavailable(err)
	}
	reply := replies + "." + answer.RequestID
	body, err := form.encode(answer)
	switch {
	case err != nil:
		s.sayAtTimes("bad_answer", "catch-up has made an answer of no valid form", "call", form.verb, "session", caller.Session, "error", err)
	case answer.Result == nil || form.send == nil:
		if p.answer.Publish(reply, body) != nil {
			return outcomeNotSent
		}
		return outcome
	case form.send(reply, body):
		return outcome
	}
	if err == nil && form.judging != nil {
		err = form.judging.explain(ctx, errNotSent)
	}
	answer.Result, answer.Refusal = nil, askAgain(calls.Wait(err))
	if body, err = form.encode(answer); err == nil {
		_ = p.answer.Publish(reply, body)
	}
	return outcomeNotSent
}

func soonInACrowd(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, natsversion.ErrHubUnread) {
		return calls.Soon(err)
	}
	return err
}

func askAgain(after time.Duration, gapsFull bool) *native.SessionCallRefusal {
	return &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: uint64(after.Milliseconds()), GapsFull: gapsFull}
}

func refusalOf(err error) (refusal *native.SessionCallRefusal, outcome string) {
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
	}
	return refusal, refusal.Code
}

func (s *Service) serveList(ctx, waiting context.Context, p *logins, msg *nats.Msg, list readList) (outcome string) {
	on := &judging{p: p}
	return serveCall(ctx, s, p, msg, callForm[native.SessionListRequest, native.SessionListResult]{
		verb:   native.SessionCallVerbList,
		decode: func([]byte) (native.SessionListRequest, error) { return list.request, list.unread },
		id:     func(request native.SessionListRequest) string { return request.RequestID },
		check: func(caller calls.Caller, request native.SessionListRequest) error {
			if request.Presence != nil && request.Presence.SessionID != caller.Session {
				return errors.New("its presence is not of the session of its subject")
			}
			return nil
		},
		noRoom:  list.noRoom,
		judging: on,
		turn: func(caller calls.Caller, request native.SessionListRequest) (done func(), err error) {
			switch {
			case request.Start:
				done, err := s.signInTurn(waiting, p, caller.Session)
				return done, on.explain(ctx, err)
			case request.End != "":
				return func() {}, nil
			}
			return s.changeTurn(ctx)
		},
		carryOut: func(ctx context.Context, caller calls.Caller, request native.SessionListRequest) (native.SessionListResult, error) {
			carryOut := func() (native.SessionListResult, error) {
				result, err := s.calls.List(ctx, p.conns(), caller, request, func(ctx context.Context) error {
					return s.writeSignIn(ctx, p, caller.Session, *request.Presence)
				})
				return result, on.explain(ctx, err)
			}
			if request.End != "" {
				return s.endOnce(ctx, caller.Session, request.End, carryOut)
			}
			return carryOut()
		},
		encode:      native.EncodeSessionListAnswer,
		outcome:     func(result native.SessionListResult) string { return result.Status },
		unavailable: func(err error) string { return unavailableList(list.request, err) },
	})
}

func unavailableList(request native.SessionListRequest, err error) (outcome string) {
	var again *lists.TryAgain
	crowded := errors.As(err, &again) && again.Crowded
	switch {
	case request.End != "":
		return outcomeEndUnavailable
	case crowded && again.Group:
		return outcomeNoGroup
	case crowded:
		return outcomeNoPlace
	}
	return native.SessionCallRefusalUnavailable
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
	verified, _, err := native.ValidateRoleAuthority(native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: caller.Session, ContextID: caller.ContextID}, authority, nil)
	if err != nil {
		return caller, replies, errors.New("its header of the rights does not give the context of its subject")
	}
	caller.Scope = verified.Scope
	return caller, replies, nil
}

func (s *Service) writeSignIn(ctx context.Context, p *logins, session string, record native.Presence) error {
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, storeTimeout)
	defer cancel()
	place, err := s.requestPlaces.TakeWrite(ctx, stores.SignIn)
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
	s.series.cases.Inc(string(calls.BuildRefused))
	if !told {
		s.logger.Error("catch-up has found what an operator has to know", "case", string(calls.BuildRefused), "error", err)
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
