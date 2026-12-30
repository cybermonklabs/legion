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
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	callsAtOnce = 2048
	callLimit   = 9 * time.Second

	// faultWait is for a fault of the caller's library, which a quick repeat does not mend.
	faultWait = time.Minute

	buildRefused lists.Case = "build_refused"
)

// sessionCalls is what the service asks of calls.Calls.
type sessionCalls interface {
	List(ctx context.Context, conn *nats.Conn, caller calls.Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error)
	MailStands(ctx context.Context, conn *nats.Conn, session string) (native.HeartbeatMail, error)
}

func callPrefix(verb string) string { return native.CatchupPrefix + verb + ".session." }

var listSubjects = callPrefix(native.SessionCallVerbList) + "*.*"

func (s *Service) subscribeCalls(p *logins) error {
	sub, err := p.answer.QueueSubscribe(listSubjects, natsgrant.CatchupQueue, func(msg *nats.Msg) { s.takeList(p, msg) })
	if err != nil {
		return fmt.Errorf("subscribe to the calls of %s: %w", native.SessionCallVerbList, err)
	}
	if err := sub.SetPendingLimits(requestsAtOnce, pendingBytes); err != nil {
		return fmt.Errorf("bound the waiting calls of %s: %w", native.SessionCallVerbList, err)
	}
	p.calls = sub
	return nil
}

func refusesList(err error) bool { return strings.Contains(err.Error(), `"`+listSubjects+`"`) }

func (s *Service) takeList(p *logins, msg *nats.Msg) {
	ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), callLimit)
	s.countDroppedCalls(p, msg.Sub)
	s.callPlaces <- struct{}{}
	p.underWay.Go(func() {
		defer cancel()
		defer func() { <-s.callPlaces }()
		s.series.calls.Inc(native.SessionCallVerbList, s.serveList(ctx, p, msg))
	})
}

func (s *Service) serveList(ctx context.Context, p *logins, msg *nats.Msg) (outcome string) {
	caller, replies, unstated := callerOf(msg, native.SessionCallVerbList)
	var request native.SessionListRequest
	var err error
	if replies == "" {
		err = errors.New("its subject names no session and context")
	} else {
		request, err = native.DecodeSessionListRequest(msg.Data)
	}
	if err == nil && request.Presence != nil && request.Presence.SessionID != caller.Session {
		err = errors.New("its presence is not of the session of its subject")
	}
	answer := native.SessionCallAnswer[native.SessionListResult]{RequestID: request.RequestID}
	switch {
	case err != nil:
		s.logger.Warn("catch-up refuses a call", "call", native.SessionCallVerbList, "session", caller.Session, "error", err)
		if request.RequestID == "" {
			return outcomeNoRequestID
		}
		answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}
	case unstated != nil:
		s.sayAtTimes("rights", "catch-up cannot go by the rights that a call states", "call", native.SessionCallVerbList, "session", caller.Session, "error", unstated)
		answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: uint64(faultWait.Milliseconds())}
	default:
		result, err := s.list(ctx, p, caller, request)
		if refused := (*calls.Refused)(nil); errors.As(err, &refused) {
			answer.Refusal = &native.SessionCallRefusal{Code: refused.Code}
		} else if err != nil {
			after, gapsFull := calls.Wait(err)
			answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: uint64(after.Milliseconds()), GapsFull: gapsFull}
		} else {
			answer.Result = &result
		}
	}
	return s.sendList(p, replies+"."+request.RequestID, caller.Session, answer)
}

func (s *Service) list(ctx context.Context, p *logins, caller calls.Caller, request native.SessionListRequest) (native.SessionListResult, error) {
	if err := s.askGate(ctx, p); err != nil {
		return native.SessionListResult{}, err
	}
	return unlessEnded(ctx, func() (native.SessionListResult, error) {
		return s.calls.List(ctx, p.store.Conn, caller, request, func(ctx context.Context) error {
			return s.writeSignIn(ctx, p, caller.Session, *request.Presence)
		})
	}, nil)
}

func (s *Service) sendList(p *logins, reply, session string, answer native.SessionCallAnswer[native.SessionListResult]) (outcome string) {
	body, err := native.EncodeSessionListAnswer(answer)
	if err != nil {
		s.logger.Error("catch-up has made an answer of no valid form", "call", native.SessionCallVerbList, "session", session, "error", err)
		return outcomeNotSent
	}
	if err := p.answer.Publish(reply, body); err != nil {
		return outcomeNotSent
	}
	if answer.Refusal != nil {
		return answer.Refusal.Code
	}
	return answer.Result.Status
}

// callerOf reads who calls from the subject of msg, and the caller's rights from its header. replies is empty where the
// subject names no session and context, so that no answer has an address. An error says why the header does not count.
func callerOf(msg *nats.Msg, verb string) (caller calls.Caller, replies string, err error) {
	caller.Session, caller.ContextID, _ = strings.Cut(strings.TrimPrefix(msg.Subject, callPrefix(verb)), ".")
	if replies, err = native.SessionServiceReplyPrefix(caller.Session, caller.ContextID); err != nil {
		return caller, "", err
	}
	stated := msg.Header.Values(rolecaller.AuthorityHeader)
	if len(stated) != 1 {
		return caller, replies, fmt.Errorf("it has %d headers of the rights, not one", len(stated))
	}
	// The errors of the two functions can quote the header, and no log line may.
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

// writeSignIn takes a place of the writes that are no heartbeats', so that many sign-ins keep no heartbeat waiting.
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

// askGate asks nothing for a call whose time is over, since the answer would look like a build that cannot be read.
func (s *Service) askGate(ctx context.Context, p *logins) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := p.serving(ctx)
	s.gateSays(err)
	return err
}

// gateSays counts each refusal, and logs one until the gate serves again or gives another reason, since every call and
// every heartbeat with mail asks. A build that cannot be read is one reason, in whatever words it fails.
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

// sayAtTimes logs line at most once every sayEvery for each kind, and then with the number of those left out.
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
	more := dropped - p.callsDropped
	if err != nil || more <= 0 {
		return
	}
	p.callsDropped = dropped
	s.series.callsDropped.Add(int64(more))
	s.sayAtTimes("calls_dropped", "catch-up could not take calls as fast as they came", "dropped", more)
}
