package catchup

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// badRequestCode is the code of NATS Services' error answer to a body that names no request id
// the endpoint's answer can carry (refuseBody), as HTTP's 400 is.
const badRequestCode = "400"

// endpoint is one endpoint of the service: the name NATS Services lists it under, the subject it
// takes requests on, and the handler of one request, which answers it and returns the failure of
// its answer's publish.
type endpoint struct {
	name    string
	subject string
	handle  func(ctx context.Context, req micro.Request) error
}

// answering is how an endpoint whose requests are Req answers with Ans: a request's request id,
// and the answer to a request id that carries refusal in place of a result. topics says the
// request adds its topics to its context, so a body whose one refusal is a topics list past
// listenerwire.CatchupTopicsMax would leave the context more topics than that, and is answered
// too_many_topics (pastTopicsBound).
type answering[Req, Ans listenerwire.CatchupWireType] struct {
	requestID func(Req) string
	refused   func(requestID string, refusal *listenerwire.CatchupRefusal) Ans
	topics    bool
}

// endpoints is every endpoint of the service: one for each verb of listenerwire.AllCatchupVerbs on
// envoy.catchup.v1.<verb>.session.<sid>.<ctx>, which the session account imports, the Legion
// daemon's trusted read on envoy.catchup.v1.read.daemon.<token>, the read of any other caller kind
// on envoy.catchup.v1.read.>, which no account imports, and the operator's replay on
// envoy.catchup.v1.replay.operator.<identity>; neither of the last three does the session account
// import.
//
// The tail check (serveTail), the catch-up request's store in the work queue (serveCatchup), the
// contexts' registration, follow, unfollow and retirement (serveRegister, serveFollow,
// serveUnfollow, serveRetire), the stored read (serveStoredRead) and the daemon's read
// (serveDaemonRead) are served. The three read endpoints share one handler (reads), so a read that
// matches two of their subjects is answered alike by either, and a read of a kind the closed list
// does not hold is refused bad_request. Each other endpoint answers every request of its own type
// unavailable with the one-second retry (unavailable), and the library asks again: the dead letter,
// the sender budget's reserve and settle, and the replay.
func (s *Service) endpoints() []endpoint {
	tail := answering[listenerwire.CatchupTailRequest, listenerwire.CatchupTailAnswer]{
		requestID: func(r listenerwire.CatchupTailRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupTailAnswer {
			return listenerwire.CatchupTailAnswer{RequestID: id, Refusal: refusal}
		},
	}
	catchup := answering[listenerwire.CatchupCatchupRequest, listenerwire.CatchupCatchupAnswer]{
		requestID: func(r listenerwire.CatchupCatchupRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupCatchupAnswer {
			return listenerwire.CatchupCatchupAnswer{RequestID: id, Refusal: refusal}
		},
	}
	register := answering[listenerwire.CatchupRegisterRequest, listenerwire.CatchupRegisterAnswer]{
		requestID: func(r listenerwire.CatchupRegisterRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupRegisterAnswer {
			return listenerwire.CatchupRegisterAnswer{RequestID: id, Refusal: refusal}
		},
		topics: true,
	}
	follow := answering[listenerwire.CatchupFollowRequest, listenerwire.CatchupFollowAnswer]{
		requestID: func(r listenerwire.CatchupFollowRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupFollowAnswer {
			return listenerwire.CatchupFollowAnswer{RequestID: id, Refusal: refusal}
		},
		topics: true,
	}
	unfollow := answering[listenerwire.CatchupUnfollowRequest, listenerwire.CatchupUnfollowAnswer]{
		requestID: func(r listenerwire.CatchupUnfollowRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupUnfollowAnswer {
			return listenerwire.CatchupUnfollowAnswer{RequestID: id, Refusal: refusal}
		},
	}
	retire := answering[listenerwire.CatchupRetireRequest, listenerwire.CatchupRetireAnswer]{
		requestID: func(r listenerwire.CatchupRetireRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupRetireAnswer {
			return listenerwire.CatchupRetireAnswer{RequestID: id, Refusal: refusal}
		},
	}
	deadLetter := answering[listenerwire.CatchupDeadLetterRequest, listenerwire.CatchupDeadLetterAnswer]{
		requestID: func(r listenerwire.CatchupDeadLetterRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupDeadLetterAnswer {
			return listenerwire.CatchupDeadLetterAnswer{RequestID: id, Refusal: refusal}
		},
	}
	reserve := answering[listenerwire.CatchupReserveRequest, listenerwire.CatchupReserveAnswer]{
		requestID: func(r listenerwire.CatchupReserveRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupReserveAnswer {
			return listenerwire.CatchupReserveAnswer{RequestID: id, Refusal: refusal}
		},
	}
	settle := answering[listenerwire.CatchupSettleRequest, listenerwire.CatchupSettleAnswer]{
		requestID: func(r listenerwire.CatchupSettleRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupSettleAnswer {
			return listenerwire.CatchupSettleAnswer{RequestID: id, Refusal: refusal}
		},
	}
	storedRead := answering[listenerwire.CatchupStoredReadRequest, listenerwire.CatchupStoredReadAnswer]{
		requestID: func(r listenerwire.CatchupStoredReadRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupStoredReadAnswer {
			return listenerwire.CatchupStoredReadAnswer{RequestID: id, Refusal: refusal}
		},
	}
	daemonRead := answering[listenerwire.CatchupDaemonReadRequest, listenerwire.CatchupDaemonReadAnswer]{
		requestID: func(r listenerwire.CatchupDaemonReadRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupDaemonReadAnswer {
			return listenerwire.CatchupDaemonReadAnswer{RequestID: id, Refusal: refusal}
		},
	}
	replay := answering[listenerwire.CatchupReplayRequest, listenerwire.CatchupReplayAnswer]{
		requestID: func(r listenerwire.CatchupReplayRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupReplayAnswer {
			return listenerwire.CatchupReplayAnswer{RequestID: id, Refusal: refusal}
		},
	}
	session := func(verb listenerwire.CatchupVerb, handle func(context.Context, micro.Request) error) endpoint {
		return endpoint{name: string(verb), subject: native.CatchupPrefix + string(verb) + ".session.*.*", handle: handle}
	}
	read := reads(handler(storedRead, s.serveStoredRead), handler(daemonRead, s.serveDaemonRead))
	return []endpoint{
		session(listenerwire.CatchupVerbTail, handler(tail, s.serveTail)),
		session(listenerwire.CatchupVerbCatchup, handler(catchup, s.serveCatchup)),
		session(listenerwire.CatchupVerbRegister, handler(register, s.serveRegister)),
		session(listenerwire.CatchupVerbFollow, handler(follow, s.serveFollow)),
		session(listenerwire.CatchupVerbUnfollow, handler(unfollow, s.serveUnfollow)),
		session(listenerwire.CatchupVerbRetire, handler(retire, s.serveRetire)),
		session(listenerwire.CatchupVerbDeadLetter, handler(deadLetter, unavailable(deadLetter))),
		session(listenerwire.CatchupVerbReserve, handler(reserve, unavailable(reserve))),
		session(listenerwire.CatchupVerbSettle, handler(settle, unavailable(settle))),
		session(listenerwire.CatchupVerbRead, read),
		{
			name:    "daemon-read",
			subject: daemonReadPrefix + "*",
			handle:  read,
		},
		{
			name:    "read-other-kinds",
			subject: readPrefix + ">",
			handle:  read,
		},
		{
			name:    listenerwire.CatchupReplayVerb,
			subject: native.CatchupPrefix + listenerwire.CatchupReplayVerb + "." + listenerwire.CatchupOperatorKind + ".*",
			handle:  handler(replay, unavailable(replay)),
		},
	}
}

// handler is the handler of an endpoint that answers as a says: it reads a request's body as Req,
// refuses a body that does not decode as one (refuseBody), so a body of another type, a JetStream
// acknowledgement forwarded into the store account among them, does nothing, and answers one that
// does with serve's answer, or answers nothing where serve reports none is owed. A body of a
// request that adds topics, whose one refusal is its topics list past its bound, is answered
// too_many_topics instead, and nothing is done (pastTopicsBound).
func handler[Req, Ans listenerwire.CatchupWireType](a answering[Req, Ans], serve func(ctx context.Context, req micro.Request, request Req) (Ans, bool)) func(context.Context, micro.Request) error {
	return func(ctx context.Context, req micro.Request) error {
		request, err := listenerwire.DecodeCatchup[Req](req.Data())
		if err != nil && a.topics {
			if cut, past := pastTopicsBound[Req](req.Data(), err); past {
				refusal := &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalTooManyTopics}
				encoded, err := listenerwire.EncodeCatchup(a.refused(a.requestID(cut), refusal))
				if err != nil {
					return err
				}
				return req.Respond(encoded)
			}
		}
		if err != nil {
			return refuseBody(req, a)
		}
		answer, owed := serve(ctx, req, request)
		if !owed {
			return nil
		}
		encoded, err := listenerwire.EncodeCatchup(answer)
		if err != nil {
			return err
		}
		return req.Respond(encoded)
	}
}

// pastTopicsBound reports whether err, body's refusal as a Req, is its topics list past
// listenerwire.CatchupTopicsMax and nothing else: the codec refused a list past its bound
// (listenerwire.ErrCatchupListPastBound), and body decodes once its topics are cut to that bound,
// which it returns so. The codec stops at its first refusal, so the cut body is decoded whole to
// find any other.
func pastTopicsBound[Req listenerwire.CatchupWireType](body []byte, err error) (Req, bool) {
	var cut Req
	if !errors.Is(err, listenerwire.ErrCatchupListPastBound) {
		return cut, false
	}
	var fields map[string]json.RawMessage
	var topics []json.RawMessage
	if json.Unmarshal(body, &fields) != nil || json.Unmarshal(fields["topics"], &topics) != nil || len(topics) <= listenerwire.CatchupTopicsMax {
		return cut, false
	}
	within, err := json.Marshal(topics[:listenerwire.CatchupTopicsMax])
	if err != nil {
		return cut, false
	}
	fields["topics"] = within
	trimmed, err := json.Marshal(fields)
	if err != nil {
		return cut, false
	}
	cut, err = listenerwire.DecodeCatchup[Req](trimmed)
	return cut, err == nil
}

// refuseBody answers a request whose body does not decode as the endpoint's request type with the
// bad_request refusal. Where the body is a JSON object whose request_id the endpoint's answer can
// carry, it answers that answer, so the client that sent it takes the refusal as its attempt's
// answer. Any other body names no attempt, and the endpoint's answer cannot be written without one,
// so it answers NATS Services' error answer: no body, with code badRequestCode and the refusal's
// code as its description, which NATS Services counts among the endpoint's errors.
func refuseBody[Req, Ans listenerwire.CatchupWireType](req micro.Request, a answering[Req, Ans]) error {
	var fields map[string]json.RawMessage
	var requestID string
	if json.Unmarshal(req.Data(), &fields) == nil && json.Unmarshal(fields["request_id"], &requestID) == nil && requestID != "" {
		refusal := &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}
		if answer, err := listenerwire.EncodeCatchup(a.refused(requestID, refusal)); err == nil {
			return req.Respond(answer)
		}
	}
	return req.Error(badRequestCode, string(listenerwire.CatchupRefusalBadRequest), nil)
}

// unavailable answers every request with the unavailable refusal and its retry,
// listenerwire.CatchupUnavailableRetryAfterMs, after which the library sends the request again:
// the answer of an endpoint whose operation this build does not serve.
func unavailable[Req, Ans listenerwire.CatchupWireType](a answering[Req, Ans]) func(context.Context, micro.Request, Req) (Ans, bool) {
	return func(_ context.Context, _ micro.Request, request Req) (Ans, bool) {
		return a.refused(a.requestID(request), unavailableRefusal()), true
	}
}

// serve is the NATS Services handler of e: it runs e's handler on a goroutine of its own for each
// request, so the endpoint's requests are answered beside each other rather than one after
// another, each under a context derived from the stop channel (serviceboot.FromStop). Once Stop
// has begun, a request still delivered runs on the subscription's goroutine instead, under a
// context already ended, so Stop's wait for the handlers counts no handler that starts after it.
// A failed publish of an answer is logged, unless the request named no reply subject, as a
// forwarded acknowledgement does: no answer is owed to it.
func (s *Service) serve(e endpoint) micro.HandlerFunc {
	run := func(req micro.Request) {
		ctx, cancel := serviceboot.FromStop(context.Background(), s.stop)
		defer cancel()
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		if err := e.handle(ctx, req); err != nil && req.Reply() != "" {
			s.logger.Warn("catch-up answer failed", "endpoint", e.name, "subject", req.Subject(), "error", err)
		}
	}
	return func(req micro.Request) {
		s.mu.Lock()
		stopping := s.stopping
		if !stopping {
			s.handlers.Add(1)
		}
		s.mu.Unlock()
		if stopping {
			run(req)
			return
		}
		go func() {
			defer s.handlers.Done()
			run(req)
		}()
	}
}
