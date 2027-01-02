package envoybus

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/rolecaller"
)

// ErrNobodyListens is the server's answer to a RoleService request on a subject that no client
// subscribes. It is not ErrNoResponders, which Rooms.Request answers, and errors.Is tells them apart.
var ErrNobodyListens error = bus.ErrNobodyListens

// ErrRepliesRefused is ErrRefused where the server refuses the subscription that the answer arrives on.
var ErrRepliesRefused error = bus.ErrRepliesRefused

// ErrLimitPassed is the answer to a request whose limitPassed held right before the send. Nothing went out.
var ErrLimitPassed error = bus.ErrRequestLimitPassed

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

// RoleService owns a connection that asks the role service, and knows whether the answers can arrive on
// it. Its methods may be called at once from many goroutines.
type RoleService struct {
	requester              *bus.EndpointRequester
	subject, read, holders string
}

// RoleServiceOption changes what ConnectRoleService opens.
type RoleServiceOption func(*roleServiceOptions)

type roleServiceOptions struct {
	clock      clock.Clock
	credential *natscred.Credential
	dial       []bus.DialOption
}

// WithRoleServiceClock times two waits on c in place of the machine's clock: the one before a
// connection whose replies the server refuses is opened again, and the one before a connection closed
// for good is dialled again.
func WithRoleServiceClock(c clock.Clock) RoleServiceOption {
	return func(o *roleServiceOptions) { o.clock = c }
}

// WithRoleServiceCredential logs in with credential, which the process read once at its start, at each
// dial. Without it each dial reads the credential that the environment names again: a seed that is
// handed over once is gone by then, and a changed file is another user than the process's own.
func WithRoleServiceCredential(credential natscred.Credential) RoleServiceOption {
	return func(o *roleServiceOptions) { o.credential = &credential }
}

// WithRoleServiceDial dials with options too, as ConnectDispatchSessions does.
func WithRoleServiceDial(options ...bus.DialOption) RoleServiceOption {
	return func(o *roleServiceOptions) { o.dial = append(o.dial, options...) }
}

// ReplyState says whether the answers to the requests of a RoleService or a DispatchSessions can arrive.
type ReplyState string

const (
	// RepliesNotConnected is the state before the first connection.
	RepliesNotConnected ReplyState = ReplyState(bus.RepliesNotConnected)
	// RepliesPending is the state from the first connection until the server has admitted or refused
	// its reply subscriptions.
	RepliesPending ReplyState = ReplyState(bus.RepliesPending)
	// RepliesConfirmed says that the server admits the subscriptions that answers arrive on.
	RepliesConfirmed ReplyState = ReplyState(bus.RepliesConfirmed)
	// RepliesRefused says that the server refuses them, or that a connection closed for good could not
	// be dialled again. The client opens a refused connection again every 30 seconds until the server
	// admits them.
	RepliesRefused ReplyState = ReplyState(bus.RepliesRefused)
)

// ConnectRoleService opens a connection for requests on subject and for the reads of the same caller,
// in the background and with the credentials in environment. It refuses every subject but the two
// endpoints with ErrNotRoleServiceEndpoint, and an empty inboxPrefix, before it connects: the role
// service answers under Dispatch's own prefix alone, so a request under the NATS library's would look
// unanswered. It blocks for up to 5 seconds where the server takes the first connection and holds its
// handshake.
func ConnectRoleService(name string, urls []string, environment func(string) (string, bool), inboxPrefix, subject string, options ...RoleServiceOption) (*RoleService, error) {
	read, holders, err := bus.RoleReadEndpoints(subject)
	if err != nil {
		return nil, err
	}
	var opts roleServiceOptions
	for _, option := range options {
		option(&opts)
	}
	dial := append([]bus.DialOption{bus.WithClock(opts.clock)}, opts.dial...)
	if opts.credential != nil {
		credential, err := bus.WithProcessCredential(*opts.credential)
		if err != nil {
			return nil, err
		}
		dial = append(dial, credential)
	}
	requester, err := bus.ConnectEndpointRequester(name, urls, environment, inboxPrefix, dial...)
	if err != nil {
		return nil, err
	}
	return &RoleService{requester: requester, subject: subject, read: read, holders: holders}, nil
}

// Request publishes body at most once and returns the first answer. It reads neither body. It waits
// until ctx ends, or 10 seconds under a ctx with no deadline, for the connection and for the answer.
// limitPassed, where it is not nil, is asked once the connection can carry the request and right before
// it leaves: a request that waited for its connection then does not leave after its caller's limit.
//
// Its error names the reply subject it allocated and matches exactly one of these. The role service
// has not taken the request, so a repeat is no second one:
//
//   - ErrTooLarge: body is past the server's max payload. A smaller one can pass.
//   - ErrRefused: the server refuses the send, or the subscription that the answer arrives on
//     (ErrRepliesRefused too, and ReplyState is then RepliesRefused). A repeat fails until the grant
//     changes.
//   - ErrNobodyListens: no client subscribes the endpoint.
//   - ErrReconnecting: ctx ended before the connection could carry the request.
//   - ErrClosed: the request was made after Close.
//   - ErrLimitPassed: limitPassed held.
//
// The role service may have taken the request, so a repeat is safe only where the service knows it
// by its body for the same request:
//
//   - ctx's own error: no answer came in time. The error carries the server's words where the server
//     refused a send while several were on their way, since its refusal does not say which
//     (ServerRefusal).
//   - ErrLostWithConnection: the connection was lost or closed, or its write failed.
//
// A body whose write had stalled when ctx ended can still reach the role service after Request has
// returned, so the caller never changes body.
func (s *RoleService) Request(ctx context.Context, body []byte, limitPassed func() bool) (RoleServiceAnswer, error) {
	return s.ask(ctx, s.subject, nil, body, limitPassed)
}

// Read asks who holds one role (native.RoleLeaseReadRequest). authority states the caller's scope
// (native.EncodeRoleRequestAuthority), and the role service tells no holder to a caller that states none or
// another one. Read's errors are those of Request, and a repeat is always safe.
func (s *RoleService) Read(ctx context.Context, authority string, body []byte) (RoleServiceAnswer, error) {
	return s.ask(ctx, s.read, map[string][]string{rolecaller.AuthorityHeader: {authority}}, body, nil)
}

// Holders asks for one page of every role with its holder (native.RoleHoldersRequest). authority and its
// errors are those of Read, and a repeat is always safe.
func (s *RoleService) Holders(ctx context.Context, authority string, body []byte) (RoleServiceAnswer, error) {
	return s.ask(ctx, s.holders, map[string][]string{rolecaller.AuthorityHeader: {authority}}, body, nil)
}

func (s *RoleService) ask(ctx context.Context, subject string, header map[string][]string, body []byte, limitPassed func() bool) (RoleServiceAnswer, error) {
	reply, answer, err := s.requester.RequestWithHeader(ctx, subject, header, body, limitPassed)
	if err != nil {
		return RoleServiceAnswer{}, fmt.Errorf("request to %s with reply_subject %s: %w", subject, reply, err)
	}
	headers := map[string][]string(answer.Header)
	if headers == nil {
		headers = map[string][]string{}
	}
	return RoleServiceAnswer{ReplySubject: reply, Subject: answer.Subject, Headers: headers, Body: answer.Data}, nil
}

// ServerRefusal gives the server's own words where err, an error of RoleService.Request or of an
// endpoint of DispatchSessions, holds its refusal of a right: under ErrRefused, and under ctx's own
// error where the server refused a send while several were on their way. The second still matches
// ctx's error alone, since that request may have been taken.
func ServerRefusal(err error) (words string, refused bool) { return bus.ServerRefusal(err) }

// ReplyState answers the state and, under RepliesRefused alone, the server's words. A lost
// connection keeps the last confirmed or refused state, until the next connection settles its own.
func (s *RoleService) ReplyState() (ReplyState, string) {
	state, words := s.requester.ReplyState()
	return ReplyState(state), words
}

// WasConfirmed says whether ReplyState was RepliesConfirmed at any time since ConnectRoleService.
// ReplyState answers the last state alone, so its caller can miss one that a refusal followed.
func (s *RoleService) WasConfirmed() bool { return s.requester.WasConfirmed() }

// MaxPayload is the server's limit in bytes for one message, its headers included, or 0 where no
// connection has told it yet. Request refuses a body past it with ErrTooLarge.
func (s *RoleService) MaxPayload() int64 { return s.requester.MaxPayload() }

// AwaitReplies returns nil once ReplyState is RepliesConfirmed or RepliesRefused, ctx's error where
// ctx ends first, and ErrLostWithConnection where Close comes first.
func (s *RoleService) AwaitReplies(ctx context.Context) error { return s.requester.AwaitReplies(ctx) }

// Close ends each waiting call with ErrLostWithConnection at once and closes the connection. It has no
// bound of its own: it waits for a dial, a handshake or a stalled write of the NATS client, 5 seconds
// each, so a caller at its exit bounds it.
func (s *RoleService) Close() { s.requester.Close() }
