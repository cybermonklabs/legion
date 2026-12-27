package catchup

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
	handle  func(ctx context.Context, req *bus.ServiceRequest) error
}

type requestReceivedAtContext struct{}

// answering is how an endpoint whose requests are Req answers with Ans: a request's request id,
// the request's member that holds it where that is not request_id (idField), and the answer to a
// request id that carries refusal in place of a result. undecoded, where set, is told of each request
// whose body does not decode, before it is refused. admit, where set, admits each request
// before it is served and answers the release that the handler runs once the answer is built.
type answering[Req, Ans listenerwire.CatchupWireType] struct {
	requestID  func(Req) string
	idField    string
	decode     func(raw []byte) (Req, error)
	undecoded  func(req *bus.ServiceRequest, err error)
	refused    func(requestID string, refusal *listenerwire.CatchupRefusal) Ans
	send       func(context.Context, bus.SubjectWrite) error
	admit      func(req *bus.ServiceRequest, request Req) (release func(), refusal *listenerwire.CatchupRefusal)
	publishing func(ctx context.Context)
}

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
	inherited := answering[listenerwire.CatchupInheritedRequest, listenerwire.CatchupInheritedAnswer]{
		requestID: func(r listenerwire.CatchupInheritedRequest) string { return r.Request },
		idField:   "request",
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupInheritedAnswer {
			return listenerwire.CatchupInheritedAnswer{RequestID: id, Refusal: refusal}
		},
	}
	deadLetter := answering[listenerwire.CatchupDeadLetterRequest, listenerwire.CatchupDeadLetterAnswer]{
		requestID: func(r listenerwire.CatchupDeadLetterRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupDeadLetterAnswer {
			return listenerwire.CatchupDeadLetterAnswer{RequestID: id, Refusal: refusal}
		},
		undecoded: s.badDeadLetter,
	}
	charge := answering[listenerwire.CatchupChargeRequest, listenerwire.CatchupChargeAnswer]{
		requestID: func(r listenerwire.CatchupChargeRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupChargeAnswer {
			return listenerwire.CatchupChargeAnswer{RequestID: id, Refusal: refusal}
		},
	}
	texts := answering[listenerwire.CatchupTextsRequest, listenerwire.CatchupTextsAnswer]{
		requestID: func(r listenerwire.CatchupTextsRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupTextsAnswer {
			return listenerwire.CatchupTextsAnswer{RequestID: id, Refusal: refusal}
		},
		admit:      s.admitTextsRequest,
		publishing: s.hooks.textsPublishing,
	}
	replay := answering[listenerwire.CatchupReplayRequest, listenerwire.CatchupReplayAnswer]{
		requestID: func(r listenerwire.CatchupReplayRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupReplayAnswer {
			return listenerwire.CatchupReplayAnswer{RequestID: id, Refusal: refusal}
		},
	}
	dispatchUnfollow := answering[listenerwire.CatchupDispatchUnfollowRequest, listenerwire.CatchupDispatchUnfollowAnswer]{
		requestID: func(r listenerwire.CatchupDispatchUnfollowRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupDispatchUnfollowAnswer {
			return listenerwire.CatchupDispatchUnfollowAnswer{RequestID: id, Refusal: refusal}
		},
	}
	dispatchFollows := answering[listenerwire.CatchupDispatchFollowsRequest, listenerwire.CatchupDispatchFollowsAnswer]{
		requestID: func(r listenerwire.CatchupDispatchFollowsRequest) string { return r.RequestID },
		decode: func(raw []byte) (listenerwire.CatchupDispatchFollowsRequest, error) {
			return listenerwire.DecodeCatchupDispatchFollowsRequest(raw, contracts.TopicOfForms)
		},
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupDispatchFollowsAnswer {
			return listenerwire.CatchupDispatchFollowsAnswer{RequestID: id, Refusal: refusal}
		},
		admit: func(_ *bus.ServiceRequest, r listenerwire.CatchupDispatchFollowsRequest) (func(), *listenerwire.CatchupRefusal) {
			return s.admitFollows(r)
		},
		publishing: s.hooks.followsPublishing,
	}
	session := func(verb listenerwire.CatchupVerb, handle func(context.Context, *bus.ServiceRequest) error) endpoint {
		return endpoint{name: string(verb), subject: native.CatchupPrefix + string(verb) + ".session.*.*", handle: handle}
	}
	return []endpoint{
		session(listenerwire.CatchupVerbTail, handler(s, tail, s.serveTail)),
		session(listenerwire.CatchupVerbCatchup, handler(s, catchup, s.serveCatchup)),
		session(listenerwire.CatchupVerbInherited, handler(s, inherited, s.serveInherited)),
		session(listenerwire.CatchupVerbRegister, s.contextEndpoint(listenerwire.CatchupVerbRegister)),
		session(listenerwire.CatchupVerbFollow, s.contextEndpoint(listenerwire.CatchupVerbFollow)),
		session(listenerwire.CatchupVerbUnfollow, s.contextEndpoint(listenerwire.CatchupVerbUnfollow)),
		session(listenerwire.CatchupVerbRetire, s.contextEndpoint(listenerwire.CatchupVerbRetire)),
		session(listenerwire.CatchupVerbDeadLetter, handler(s, deadLetter, s.serveDeadLetter)),
		session(listenerwire.CatchupVerbCharge, handler(s, charge, s.serveCharge)),
		session(listenerwire.CatchupVerbTexts, handler(s, texts, s.serveTexts)),
		{
			name:    listenerwire.CatchupReplayVerb,
			subject: native.CatchupPrefix + listenerwire.CatchupReplayVerb + "." + listenerwire.CatchupOperatorKind + ".*",
			handle:  handler(s, replay, s.serveReplay),
		},
		{
			name:    "dispatch-unfollow",
			subject: listenerwire.CatchupDispatchUnfollowPattern,
			handle:  handler(s, dispatchUnfollow, s.serveDispatchUnfollow),
		},
		{
			name:    "dispatch-follows",
			subject: listenerwire.CatchupDispatchFollowsPattern,
			handle:  handler(s, dispatchFollows, s.serveDispatchFollows),
		},
	}
}

// storedReads is the handler of every stored-read subscription (readSubscriptions): the stored read
// (serveStoredRead) and the daemon's trusted read (serveDaemonRead), told apart by subject (reads).
func (s *Service) storedReads() func(context.Context, *bus.ServiceRequest) error {
	storedRead := answering[listenerwire.CatchupStoredReadRequest, listenerwire.CatchupStoredReadAnswer]{
		send:      s.sendReadAnswer,
		requestID: func(r listenerwire.CatchupStoredReadRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupStoredReadAnswer {
			return listenerwire.CatchupStoredReadAnswer{RequestID: id, Refusal: refusal}
		},
	}
	daemonRead := answering[listenerwire.CatchupDaemonReadRequest, listenerwire.CatchupDaemonReadAnswer]{
		send:      s.sendReadAnswer,
		requestID: func(r listenerwire.CatchupDaemonReadRequest) string { return r.RequestID },
		refused: func(id string, refusal *listenerwire.CatchupRefusal) listenerwire.CatchupDaemonReadAnswer {
			return listenerwire.CatchupDaemonReadAnswer{RequestID: id, Refusal: refusal}
		},
	}
	return reads(handler(s, storedRead, s.serveStoredRead), handler(s, daemonRead, s.serveDaemonRead))
}

// handler is the handler of an endpoint that answers as a says: it reads a request's body as Req,
// refuses a body that does not decode as one (refuseBody), so a body of another type, a JetStream
// acknowledgement forwarded into the store account among them, does nothing, and answers one that
// does with serve's answer, or answers nothing where serve reports none is owed. An admitted request
// is released once its answer is built and before the answer is sent, so a caller that holds the
// answer finds the admission free for its next request.
func handler[Req, Ans listenerwire.CatchupWireType](s *Service, a answering[Req, Ans], serve func(ctx context.Context, req *bus.ServiceRequest, request Req) (Ans, bool)) func(context.Context, *bus.ServiceRequest) error {
	return func(ctx context.Context, req *bus.ServiceRequest) error {
		request, err := a.decodeRequest(req.Data())
		if err != nil {
			if a.undecoded != nil {
				a.undecoded(req, err)
			}
			return refuseBody(ctx, req, s, a)
		}
		release := func() {}
		if a.admit != nil {
			admitted, refusal := a.admit(req, request)
			if refusal != nil {
				return a.publish(ctx, req, s, a.refused(a.requestID(request), refusal))
			}
			release = sync.OnceFunc(admitted)
		}
		defer release()
		answer, owed := serve(ctx, req, request)
		if !owed {
			return nil
		}
		if a.publishing != nil {
			a.publishing(ctx)
		}
		release()
		err = a.publish(ctx, req, s, answer)
		time.Sleep(200 * time.Millisecond)
		return err
	}
}

func (a answering[Req, Ans]) decodeRequest(raw []byte) (Req, error) {
	if a.decode != nil {
		return a.decode(raw)
	}
	return listenerwire.DecodeCatchup[Req](raw)
}

func (a answering[Req, Ans]) publish(ctx context.Context, req *bus.ServiceRequest, s *Service, answer Ans) error {
	encoded, err := listenerwire.EncodeCatchup(answer)
	if err != nil {
		return err
	}
	return a.respond(ctx, req, s, encoded, nil)
}

// refuseBody answers a request whose body does not decode as the endpoint's request type with the
// bad_request refusal. Where the body is a JSON object whose request_id the endpoint's answer can
// carry, it answers that answer, so the client that sent it takes the refusal as its attempt's
// answer. Any other body names no attempt, and the endpoint's answer cannot be written without one,
// so it answers NATS Services' error answer: no body, with code badRequestCode and the refusal's
// code as its description, which NATS Services counts among the endpoint's errors.
func refuseBody[Req, Ans listenerwire.CatchupWireType](ctx context.Context, req *bus.ServiceRequest, s *Service, a answering[Req, Ans]) error {
	var fields map[string]json.RawMessage
	var requestID string
	idField := a.idField
	if idField == "" {
		idField = "request_id"
	}
	if json.Unmarshal(req.Data(), &fields) == nil && json.Unmarshal(fields[idField], &requestID) == nil && requestID != "" {
		refusal := &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}
		if answer, err := listenerwire.EncodeCatchup(a.refused(requestID, refusal)); err == nil {
			return a.respond(ctx, req, s, answer, nil)
		}
	}
	if a.send != nil {
		return a.respond(ctx, req, s, nil, map[string][]string{"Nats-Service-Error-Code": {badRequestCode}, "Nats-Service-Error": {string(listenerwire.CatchupRefusalBadRequest)}})
	}
	return s.answerError(ctx, req, badRequestCode, string(listenerwire.CatchupRefusalBadRequest))
}

func (a answering[Req, Ans]) respond(ctx context.Context, req *bus.ServiceRequest, s *Service, body []byte, header map[string][]string) error {
	if a.send == nil {
		return s.answerRequest(ctx, req, body, header)
	}
	return a.send(ctx, bus.SubjectWrite{Subject: req.Reply(), Header: header, Data: body})
}

func (s *Service) answerRequest(ctx context.Context, req *bus.ServiceRequest, body []byte, header map[string][]string) error {
	if err := s.holdAnswer(ctx); err != nil {
		return err
	}
	return req.Respond(body, header)
}

func (s *Service) answerError(ctx context.Context, req *bus.ServiceRequest, code, description string) error {
	if err := s.holdAnswer(ctx); err != nil {
		return err
	}
	return req.Error(code, description, nil)
}

// serve is the handler of e's requests, on its NATS Services endpoint (bus.Service.AddEndpoint) or
// on a stored-read subscription (readSubscriptions). A request whose caller kind the service serves
// and whose reply is outside that kind's reply family (outsideReplyFamily), no reply and a JetStream
// acknowledgement subject among them, is dropped before e's handler, with no answer, no read and no
// write, and logged: a store-account identity that delivers a stored body onto e's subject, by a
// consumer or with a reply it chose, so gets nothing done. serve runs e's
// handler on a goroutine of its own for each other request (goTracked), so the endpoint's requests
// are answered beside each other rather than one after another, each under a context that also ends
// as the stop channel closes (serviceboot.FromStop). A stored read's context also carries the one
// serve took it under (storedReadCaller), so a read admitted before a stop runs to its answer under
// its own bounds while the stop ends only its wait. Once Stop has begun, a request still delivered
// runs on the subscription's goroutine instead, under a context already ended, and a stored read
// among them is refused by its admission. A request that reaches a replica that serves nothing, or
// whose hub check refuses, is not answered. A failed publish of an answer is logged,
// unless the request named no reply subject, as one of a kind the service does not serve may: no
// answer is owed to it.
func (s *Service) serve(e endpoint) func(context.Context, *bus.ServiceRequest) {
	read := slices.ContainsFunc(storedReadSubjects, func(r struct{ name, subject string }) bool { return r.name == e.name })
	queued := e.name == string(listenerwire.CatchupVerbCatchup) || e.name == string(listenerwire.CatchupVerbInherited)
	run := func(ctx context.Context, req *bus.ServiceRequest) {
		if read {
			ctx = context.WithValue(ctx, storedReadCallerContext{}, ctx)
		}
		ctx, cancel := serviceboot.FromStop(ctx, s.stop)
		defer cancel()
		if !s.checkHub(ctx) || !s.servingAfterRegistration(ctx) {
			return
		}
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		if err := e.handle(ctx, req); err != nil && req.Reply() != "" {
			s.logger.Warn("catch-up answer failed", "endpoint", e.name, "subject", req.Subject(), "error", err)
		}
	}
	return func(ctx context.Context, req *bus.ServiceRequest) {
		if queued {
			ctx = context.WithValue(ctx, requestReceivedAtContext{}, s.now())
		}
		if outsideReplyFamily(req.Subject(), req.Reply()) {
			kind, _ := callerKind(req.Subject())
			s.logger.Warn("catch-up drops a request whose reply is outside its caller kind's reply family", "endpoint", e.name, "subject", req.Subject(), "kind", kind, "reply", req.Reply())
			return
		}
		if !s.goTracked(func() { run(ctx, req) }) {
			run(ctx, req)
		}
	}
}

// goTracked runs work on a goroutine of its own, counted in s.handlers so Stop waits for it, and
// reports true; once Stop has begun it starts nothing and reports false, so Stop's wait counts no
// work that starts after it.
func (s *Service) goTracked(work func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.handlers.Add(1)
	go func() {
		defer s.handlers.Done()
		work()
	}()
	return true
}
