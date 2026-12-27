package envoybus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
)

// ErrNobodyListens is the server's answer to a request that no client subscribes the subject of.
var ErrNobodyListens error = bus.ErrNobodyListens

// SessionReplyFamily is where a session answers one request.
type SessionReplyFamily string

const (
	// SessionReplyInbox asks for the answer on _INBOX.<id>.<session id>.<token>, whatever inbox
	// prefix the connection has.
	SessionReplyInbox SessionReplyFamily = "inbox"
	// SessionReplyPrefixed asks for the answer on <prefix>.session.<session id>.<token>, under the
	// connection's own inbox prefix, which it needs.
	SessionReplyPrefixed SessionReplyFamily = "prefixed"
)

// SessionRequest is one control message for a session's agent that asks for an answer.
// RequireConnected refuses it while the connection is down.
type SessionRequest struct {
	SessionID        string
	Family           SessionReplyFamily
	Body             []byte
	RequireConnected bool
}

// SessionReplies owns a connection that reads the frames of sessions' agent streams and asks their
// agents for answers. Each method refuses a session id that is not one subject token.
type SessionReplies struct {
	requester *bus.SessionRequester
}

// ConnectSessionReplies opens the connection in the background using the credentials in
// environment, as ConnectKeptExpiries does. A non-empty inboxPrefix names the connection's reply
// inboxes; an empty one keeps nats.go's own.
func ConnectSessionReplies(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*SessionReplies, error) {
	requester, err := bus.ConnectSessionRequester(name, urls, environment, inboxPrefix)
	if err != nil {
		return nil, err
	}
	return &SessionReplies{requester: requester}, nil
}

// RequestSessionReply sends request once and returns the first answer. It owns the reply subject,
// which it builds for the request's family, and its subscription. It sends nothing once send has
// ended, and waits for the answer until receive ends, with receive's own error. ErrNobodyListens
// says that no client listens for the session's requests.
func (r *SessionReplies) RequestSessionReply(send, receive context.Context, request SessionRequest) ([]byte, error) {
	return r.requester.Ask(send, receive, request.SessionID, bus.SessionReplyFamily(request.Family), request.Body, request.RequireConnected)
}

// SubscribeFrames hands deliver each frame the session publishes, one at a time, until stop.
func (r *SessionReplies) SubscribeFrames(sessionID string, deliver func([]byte)) (stop func(), err error) {
	return r.requester.SubscribeFrames(sessionID, deliver)
}

// TellSession sends the session's agent a control message that asks for no answer.
func (r *SessionReplies) TellSession(sessionID string, body []byte) error {
	return r.requester.Tell(sessionID, body)
}

// Disconnected is closed once the connection is lost. A call after a loss answers a new channel.
func (r *SessionReplies) Disconnected() <-chan struct{} { return r.requester.Disconnected() }

// Close closes the connection.
func (r *SessionReplies) Close() { r.requester.Close() }

// ErrNotRoleServiceEndpoint refuses a subject that is not one of the role service's two endpoints
// for Dispatch, envoy.roles.v1.send.dispatch.<caller> and envoy.roles.v1.read.dispatch.<caller>.
var ErrNotRoleServiceEndpoint error = bus.ErrNotRoleServiceEndpoint

// RoleServiceAnswer is one answer of the role service. ReplySubject is the inbox the request
// allocated, and Subject the subject the answer came on. Headers holds each header's values in
// order and is empty, not nil, for an answer with none. Body is the answer's exact bytes.
type RoleServiceAnswer struct {
	ReplySubject string
	Subject      string
	Headers      map[string][]string
	Body         []byte
}

// RoleService owns a connection that asks one endpoint of the role service.
type RoleService struct {
	requester *bus.RoleServiceRequester
	subject   string
}

// ConnectRoleService opens a connection for requests on subject, in the background and with the
// credentials in environment, as ConnectKeptExpiries does. It refuses every subject but the two
// endpoints with ErrNotRoleServiceEndpoint before it connects. A non-empty inboxPrefix names the
// connection's reply inboxes; an empty one keeps nats.go's own.
func ConnectRoleService(name string, urls []string, environment func(string) (string, bool), inboxPrefix, subject string) (*RoleService, error) {
	requester, err := bus.ConnectRoleServiceRequester(name, urls, environment, inboxPrefix, subject)
	if err != nil {
		return nil, err
	}
	return &RoleService{requester: requester, subject: subject}, nil
}

// Request sends body once and returns the first answer. It reads neither body. It waits until ctx
// ends, for the connection too. Its error names the reply subject it allocated, and matches
// ErrNobodyListens where no client listens on the endpoint and ctx's own error where no answer came.
func (s *RoleService) Request(ctx context.Context, body []byte) (RoleServiceAnswer, error) {
	reply, answer, err := s.requester.Request(ctx, body)
	if err != nil {
		return RoleServiceAnswer{}, fmt.Errorf("request to %s with reply_subject %s: %w", s.subject, reply, err)
	}
	headers := map[string][]string(answer.Header)
	if headers == nil {
		headers = map[string][]string{}
	}
	return RoleServiceAnswer{ReplySubject: reply, Subject: answer.Subject, Headers: headers, Body: answer.Data}, nil
}

// Close closes the connection.
func (s *RoleService) Close() { s.requester.Close() }
