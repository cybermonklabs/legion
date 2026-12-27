package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const maxSends = 32

// Endpoint takes role sends from a NATS connection as the micro service native.RoleServiceName. It
// serves at most 32 at once and answers each further one unavailable.
type Endpoint struct {
	conn    *nats.Conn
	sender  Sender
	trusted TrustedScopes
	sends   *Sends
	logger  *slog.Logger
	service micro.Service
	slots   chan struct{}
}

// Serve subscribes the endpoint on conn. A connection that is not made yet subscribes once it is.
func Serve(conn *nats.Conn, sender Sender, trusted TrustedScopes, sends *Sends, logger *slog.Logger) (*Endpoint, error) {
	e := &Endpoint{conn: conn, sender: sender, trusted: trusted, sends: sends, logger: logger, slots: make(chan struct{}, maxSends)}
	service, err := micro.AddService(conn, micro.Config{
		Name: native.RoleServiceName, Version: "1.0.0", Description: "Passes a role send on to a listener", QueueGroup: native.RoleServiceName,
	})
	if err != nil {
		return nil, err
	}
	if err := service.AddEndpoint(native.RoleSendVerb, micro.HandlerFunc(e.take), micro.WithEndpointSubject(native.RoleServicePrefix+native.RoleSendVerb+".>")); err != nil {
		return nil, errors.Join(err, service.Stop())
	}
	e.service = service
	return e, nil
}

// Stop takes no new send and returns once each send that it took is answered, or once ctx ends.
func (e *Endpoint) Stop(ctx context.Context) error {
	stopped := e.service.Stop()
	for range cap(e.slots) {
		select {
		case e.slots <- struct{}{}:
		case <-ctx.Done():
			return errors.Join(stopped, ctx.Err())
		}
	}
	return stopped
}

func (e *Endpoint) take(message micro.Request) {
	reply, data := message.Reply(), message.Data()
	verb, caller, ok := native.ParseRoleServiceSubject(message.Subject())
	if !ok || verb != native.RoleSendVerb || !native.ValidRoleServiceReply(reply, caller) {
		e.sends.count(outcomeError, foreignReply)
		e.logger.Warn("role send not answered: its subject and its reply subject are not one caller's own",
			"subject", message.Subject(), "reply", reply, "outcome", outcomeError, "reason", foreignReply)
		return
	}
	select {
	case e.slots <- struct{}{}:
		go func() {
			defer func() { <-e.slots }()
			e.serve(caller, reply, data)
		}()
	default:
		e.turnAway(caller, reply, data)
	}
}

func (e *Endpoint) turnAway(subject native.RoleServiceCaller, reply string, data []byte) {
	caller, request, admitted := e.admit(subject, reply, data)
	if !admitted {
		return
	}
	end := unavailable(request, "", tooManySends)
	e.record(caller, request, end.outcome(), end.reason, slog.String("error", "every place for a running send is taken"))
	e.respond(reply, end.answer)
}

func (e *Endpoint) serve(subject native.RoleServiceCaller, reply string, data []byte) {
	caller, request, admitted := e.admit(subject, reply, data)
	if !admitted {
		return
	}
	answer, err := e.sender.Send(context.Background(), caller, request)
	if err != nil {
		e.respondError(reply, err)
		return
	}
	e.respond(reply, answer)
}

func (e *Endpoint) admit(subject native.RoleServiceCaller, reply string, data []byte) (caller Caller, request native.RoleSendRequest, admitted bool) {
	caller.Subject = subject
	request, err := native.DecodeRoleSendRequest(data)
	var unreadable *native.RoleAuthorityError
	if err != nil && !errors.As(err, &unreadable) {
		e.refuse(caller, request, reply, &RequestError{Status: http.StatusBadRequest, Message: err.Error()})
		return caller, request, false
	}
	if err == nil {
		caller.Verified, err = native.ValidateRoleAuthority(subject, request.Authority, e.trusted.scopeOf(subject))
		if err != nil {
			caller.Verified, err = native.VerifiedDelegatedCaller{Kind: subject.Kind, Identity: subject.Identity, Session: subject.Identity, Scope: *request.Authority.Scope}, nil
			if subject.Kind != native.RoleCallerSession {
				caller.Verified.Session = ""
			}
		}
	}
	if err == nil {
		return caller, request, true
	}
	if _, fault := checkMessage(kindThatMayHaveSent(subject), request); fault != nil {
		e.refuse(caller, request, reply, fault)
		return caller, request, false
	}
	end := refused(request, native.RoleSendRefusalForbiddenCaller)
	e.record(caller, request, end.outcome(), end.reason, slog.String("error", err.Error()))
	e.respond(reply, end.answer)
	return caller, request, false
}

func kindThatMayHaveSent(subject native.RoleServiceCaller) string {
	if subject.Kind == native.RoleCallerListener {
		return native.RoleCallerDispatch
	}
	return subject.Kind
}

func (e *Endpoint) refuse(caller Caller, request native.RoleSendRequest, reply string, err *RequestError) {
	e.record(caller, request, outcomeError, invalidRequest, slog.Int("status", err.Status), slog.String("error", err.Message))
	e.respondError(reply, err)
}

func (e *Endpoint) record(caller Caller, request native.RoleSendRequest, outcome, reason string, more ...slog.Attr) {
	e.sends.count(outcome, reason)
	attrs := append(callerAttrs(caller),
		slog.String("publication_id", request.PublicationID), slog.String("outcome", outcome), slog.String("reason", reason))
	e.logger.LogAttrs(context.Background(), slog.LevelWarn, "role send refused", append(attrs, more...)...)
}

func (e *Endpoint) respond(reply string, answer native.RoleSendAnswer) {
	body, err := native.EncodeRoleSendAnswer(answer)
	if err != nil {
		e.logger.Error("role send's answer cannot be encoded", "publication_id", answer.PublicationID, "error", err)
		e.respondError(reply, err)
		return
	}
	e.publish(&nats.Msg{Subject: reply, Data: body})
}

func (e *Endpoint) respondError(reply string, err error) {
	status := http.StatusInternalServerError
	var request *RequestError
	if errors.As(err, &request) {
		status = request.Status
	}
	e.publish(&nats.Msg{Subject: reply, Header: nats.Header{
		micro.ErrorCodeHeader: {strconv.Itoa(status)}, micro.ErrorHeader: {err.Error()},
	}})
}

func (e *Endpoint) publish(answer *nats.Msg) {
	if err := e.conn.PublishMsg(answer); err != nil {
		e.logger.Error("role send's answer was not sent", "reply", answer.Subject, "error", err)
	}
}
