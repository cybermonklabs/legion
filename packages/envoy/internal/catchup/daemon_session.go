package catchup

import (
	"context"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const daemonCallsAtOnce = 10

type daemonCall[Request, Result any] struct {
	verb     string
	decode   func(raw []byte) (Request, error)
	id       func(Request) string
	carryOut func(ctx context.Context, p *logins, project string, request Request) (Result, error)
	outcome  func(Result) string
	encode   func(native.SessionCallAnswer[Result]) ([]byte, error)
}

func (s *Service) daemonCalls() []servedCall {
	turns := newFewCalls(daemonCallsAtOnce)
	return []servedCall{
		ofDaemon(s, turns, daemonCall[native.DaemonSessionReadRequest, native.DaemonSessionState]{
			verb: native.DaemonSessionReadVerb, decode: native.DecodeDaemonSessionReadRequest,
			id:       func(request native.DaemonSessionReadRequest) string { return request.RequestID },
			carryOut: s.sessionState, outcome: func(state native.DaemonSessionState) string { return state.Status },
			encode: native.EncodeDaemonSessionReadAnswer,
		}),
		ofDaemon(s, turns, daemonCall[native.DaemonSessionStopRequest, native.DaemonSessionStop]{
			verb: native.DaemonSessionStopVerb, decode: native.DecodeDaemonSessionStopRequest,
			id:       func(request native.DaemonSessionStopRequest) string { return request.RequestID },
			carryOut: s.stopSession, outcome: func(stop native.DaemonSessionStop) string { return stop.Status },
			encode: native.EncodeDaemonSessionStopAnswer,
		}),
	}
}

func daemonCallPrefix(verb string) string { return native.CatchupPrefix + verb + ".daemon." }

func ofDaemon[Request, Result any](s *Service, turns *pool, call daemonCall[Request, Result]) servedCall {
	served := s.inTime(call.verb, daemonCallPrefix(call.verb)+"*", turns, func(ctx context.Context, p *logins, msg *nats.Msg) string {
		return serveDaemon(ctx, s, p, msg, call)
	})
	served.daemons = true
	return served
}

func serveDaemon[Request, Result any](ctx context.Context, s *Service, p *logins, msg *nats.Msg, call daemonCall[Request, Result]) (outcome string) {
	token := strings.TrimPrefix(msg.Subject, daemonCallPrefix(call.verb))
	refuses := func(err error) {
		s.sayAtTimes("bad_request", "catch-up refuses a call", "call", call.verb, "daemon", token, "error", err)
	}
	var request Request
	replies, err := native.DaemonSessionReplyPrefix(token)
	if err == nil {
		request, err = call.decode(msg.Data)
	}
	answer := native.SessionCallAnswer[Result]{RequestID: call.id(request)}
	if err != nil {
		refuses(err)
		if answer.RequestID == "" {
			return outcomeNoRequestID
		}
		answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}
		outcome = answer.Refusal.Code
	} else if result, err := unlessEnded(ctx, func() (Result, error) { return call.carryOut(ctx, p, strings.ToUpper(token), request) }, nil); err != nil {
		answer.Refusal, outcome = refusalOf(err)
	} else {
		answer.Result, outcome = &result, call.outcome(result)
	}
	reply := replies + "." + answer.RequestID
	body, err := call.encode(answer)
	if err != nil {
		s.sayAtTimes("bad_answer", "catch-up has made an answer of no valid form", "call", call.verb, "daemon", token, "error", err)
		answer.Result, answer.Refusal = nil, askAgain(calls.Wait(err))
		if body, err = call.encode(answer); err == nil {
			_ = p.daemons.Publish(reply, body)
		}
		return outcomeNotSent
	}
	if p.daemons.Publish(reply, body) != nil {
		return outcomeNotSent
	}
	return outcome
}

func (s *Service) sessionState(ctx context.Context, p *logins, project string, request native.DaemonSessionReadRequest) (native.DaemonSessionState, error) {
	serves, err := s.calls.ServesDaemon(ctx, p.conns(), project, request.Session)
	if err != nil || !serves {
		return native.DaemonSessionState{Status: native.DaemonSessionNotHere}, err
	}
	heard, absenceKnown, err := s.heardBy(ctx, p, request.Session, stores.Daemon, stores.Daemon)
	if err != nil {
		return native.DaemonSessionState{}, err
	}
	return stateOf(heard.SessionPresence, absenceKnown, s.clock.Now()), nil
}

func stateOf(held presence.SessionPresence, absenceKnown bool, now time.Time) native.DaemonSessionState {
	state := native.DaemonSessionState{Status: native.DaemonSessionHere, AbsenceKnown: absenceKnown}
	for _, entry := range held.Entries {
		alone := presence.SessionPresence{Entries: []presence.PresenceEntry{entry}}
		state.Entries = append(state.Entries, native.DaemonSessionEntry{
			ClientInstanceID: entry.ClientInstanceID, Revision: entry.Revision, StoredAt: entry.StoredAt,
			Gone: alone.StateAt(now) == session.Gone,
		})
	}
	return state
}

func (s *Service) stopSession(ctx context.Context, p *logins, project string, request native.DaemonSessionStopRequest) (native.DaemonSessionStop, error) {
	serves, err := s.calls.ServesDaemon(ctx, p.conns(), project, request.Session)
	if err != nil || !serves {
		return native.DaemonSessionStop{Status: native.DaemonSessionNotHere}, err
	}
	ctx, cancel := clock.WithShownTimeout(s.clock, ctx, storeTimeout)
	defer cancel()
	js, err := jetstream.New(p.store.Conn)
	if err != nil {
		return native.DaemonSessionStop{}, err
	}
	stop, err := stores.Request(ctx, p.store.Conn, s.requestPlaces, stores.Daemon, func() (presence.StopOutcome, error) {
		write, err := s.requestPlaces.TakeWrite(ctx, stores.Daemon)
		if err != nil {
			return presence.StopOutcome{}, err
		}
		defer write.Release()
		return presence.StopIf(ctx, js, request.Session, presence.StopConditions{
			ClientInstanceID: request.ClientInstanceID, InstanceMissing: request.ClientInstanceID == "",
			Revision: request.Revision, EndedAt: request.EndedAt,
		})
	})
	return native.DaemonSessionStop{Status: string(stop.Result), Reason: string(stop.Reason)}, err
}
