package envoybus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

// ErrNobodyListens is the server's answer to a request on a subject that no client subscribes.
var ErrNobodyListens error = bus.ErrNobodyListens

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

// RoleService owns a connection that asks one endpoint of the role service, and knows whether the
// answers can arrive on it. Its methods may be called at once from many goroutines.
type RoleService struct {
	requester *bus.RoleServiceRequester
	subject   string
}

// RoleServiceOption changes what ConnectRoleService opens.
type RoleServiceOption func(*roleServiceOptions)

type roleServiceOptions struct {
	clock clock.Clock
}

// WithRoleServiceClock times the reopenings of a connection whose replies the server refuses on c
// in place of the machine's clock.
func WithRoleServiceClock(c clock.Clock) RoleServiceOption {
	return func(o *roleServiceOptions) { o.clock = c }
}

// ReplyState says whether the answers to a RoleService's requests can arrive.
type ReplyState string

const (
	// RepliesNotConnected is the state before the first connection.
	RepliesNotConnected ReplyState = ReplyState(bus.RepliesNotConnected)
	// RepliesPending is the state from the first connection until the server has admitted or refused
	// its reply subscriptions.
	RepliesPending ReplyState = ReplyState(bus.RepliesPending)
	// RepliesConfirmed says that the server admits the subscriptions that answers arrive on.
	RepliesConfirmed ReplyState = ReplyState(bus.RepliesConfirmed)
	// RepliesRefused says that the server refuses them. The connection is opened again every 30
	// seconds until the server admits them.
	RepliesRefused ReplyState = ReplyState(bus.RepliesRefused)
)

// ConnectRoleService opens a connection for requests on subject, in the background and with the
// credentials in environment. It refuses every subject but the two endpoints with
// ErrNotRoleServiceEndpoint, and an empty inboxPrefix, before it connects: the role service answers
// under Dispatch's own prefix alone, so a request under the NATS library's would look unanswered.
func ConnectRoleService(name string, urls []string, environment func(string) (string, bool), inboxPrefix, subject string, options ...RoleServiceOption) (*RoleService, error) {
	var opts roleServiceOptions
	for _, option := range options {
		option(&opts)
	}
	requester, err := bus.ConnectRoleServiceRequester(name, urls, environment, inboxPrefix, subject, bus.WithClock(opts.clock))
	if err != nil {
		return nil, err
	}
	return &RoleService{requester: requester, subject: subject}, nil
}

// Request publishes body at most once and returns the first answer. It reads neither body. It waits
// until ctx ends, or 10 seconds under a ctx with no deadline, for the connection and for the answer.
//
// Its error names the reply subject it allocated. The role service has not taken the request where
// the error matches ErrRefused (the server refuses the send or the replies), ErrTooLarge (the body
// is past the server's max payload), ErrNobodyListens, or ErrReconnecting (ctx ended before the
// connection could carry the request). Under any other error it may have taken it:
// ErrLostWithConnection where the connection was lost or closed, and ctx's own error alone where no
// answer came in time.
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

// ReplyState answers the state and, under RepliesRefused alone, the server's words. A lost
// connection keeps the last confirmed or refused state, until the next connection settles its own.
func (s *RoleService) ReplyState() (ReplyState, string) {
	state, words := s.requester.ReplyState()
	return ReplyState(state), words
}

// AwaitReplies returns nil once ReplyState is RepliesConfirmed or RepliesRefused, ctx's error where
// ctx ends first, and ErrLostWithConnection where Close comes first.
func (s *RoleService) AwaitReplies(ctx context.Context) error { return s.requester.AwaitReplies(ctx) }

// Close closes the connection and ends each waiting call with ErrLostWithConnection.
func (s *RoleService) Close() { s.requester.Close() }
