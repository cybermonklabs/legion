package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNobodyListens is the server's own answer to a request on a subject no client subscribes.
var ErrNobodyListens = errors.New("no responder listens on the request's subject")

// SessionReplyFamily is where a session answers one request.
type SessionReplyFamily string

const (
	// SessionReplyInbox is SessionReplySubject under a new nats.go inbox, whatever inbox prefix the
	// connection has. A session publishes it under SessionReplies.
	SessionReplyInbox SessionReplyFamily = "inbox"
	// SessionReplyPrefixed is PrefixedSessionReplySubject under the connection's inbox prefix. A
	// session publishes it under PrefixedSessionReplies.
	SessionReplyPrefixed SessionReplyFamily = "prefixed"
)

const prefixedSessionReplies = ".session"

// PrefixedSessionReplySubject is the reply subject of one request made of session sessionID under a
// requester's inbox prefix: <prefix>.session.<session id>.<token>, the token SessionReplySubject's.
// The first token after Dispatch's prefix says whose replies a subject carries: session is reserved
// for these, and outbox for the replies to Dispatch's outbox, which no session may publish.
func PrefixedSessionReplySubject(prefix, sessionID string) string {
	return SessionReplySubject(prefix+prefixedSessionReplies, sessionID)
}

// PrefixedSessionReplies is the publish entry that admits every PrefixedSessionReplySubject of
// session sessionID under prefix, and no other subject under it. sessionID must be one subject
// token, as SessionReplies says.
func PrefixedSessionReplies(prefix, sessionID string) string {
	return prefix + prefixedSessionReplies + "." + sessionID + ".>"
}

// SessionRequester owns the core connection on which Dispatch reads sessions' agent streams and
// asks sessions for answers: the connection behind envoybus.SessionReplies.
type SessionRequester struct {
	conn        *nats.Conn
	inboxPrefix string
}

// ConnectSessionRequester opens the connection in the background (Dial).
func ConnectSessionRequester(name string, urls []string, environment func(string) (string, bool), inboxPrefix string) (*SessionRequester, error) {
	conn, err := Dial(name, urls, environment, WithConnectInBackground(), WithSilentCutDetection(), WithInboxPrefix(inboxPrefix))
	if err != nil {
		return nil, err
	}
	CurrentLife(conn)
	return &SessionRequester{conn: conn, inboxPrefix: inboxPrefix}, nil
}

// Close closes the connection.
func (r *SessionRequester) Close() { r.conn.Close() }

// Disconnected is closed once the connection is lost (CurrentLife).
func (r *SessionRequester) Disconnected() <-chan struct{} { return CurrentLife(r.conn) }

func oneSession(sessionID string) error {
	if !native.ValidSubjectToken(sessionID) {
		return fmt.Errorf("session id %q is not one subject token", sessionID)
	}
	return nil
}

// SubscribeFrames hands deliver each frame that session sessionID publishes, until stop.
func (r *SessionRequester) SubscribeFrames(sessionID string, deliver func([]byte)) (stop func(), err error) {
	if err := oneSession(sessionID); err != nil {
		return nil, err
	}
	subscription, err := r.conn.Subscribe(contracts.AgentStreamFramesSubject(sessionID), func(frame *nats.Msg) { deliver(frame.Data) })
	if err != nil {
		return nil, err
	}
	return func() { _ = subscription.Unsubscribe() }, nil
}

// Tell sends session sessionID's agent a control message that asks for no answer.
func (r *SessionRequester) Tell(sessionID string, body []byte) error {
	if err := oneSession(sessionID); err != nil {
		return err
	}
	return r.conn.Publish(contracts.AgentStreamControlSubject(sessionID), body)
}

func (r *SessionRequester) replySubject(sessionID string, family SessionReplyFamily) (string, error) {
	switch family {
	case SessionReplyInbox:
		return SessionReplySubject(nats.NewInbox(), sessionID), nil
	case SessionReplyPrefixed:
		if r.inboxPrefix == "" {
			return "", errors.New("the prefixed session reply family needs a connection with an inbox prefix")
		}
		return PrefixedSessionReplySubject(r.inboxPrefix, sessionID), nil
	default:
		return "", fmt.Errorf("unknown session reply family %q", family)
	}
}

// Ask sends session sessionID's agent one control message and returns the first answer on a reply
// subject of family. It sends nothing once send has ended, and waits for the answer until receive
// ends. With requireConnected it sends nothing while the connection is down.
func (r *SessionRequester) Ask(send, receive context.Context, sessionID string, family SessionReplyFamily, body []byte, requireConnected bool) ([]byte, error) {
	if err := oneSession(sessionID); err != nil {
		return nil, err
	}
	reply, err := r.replySubject(sessionID, family)
	if err != nil {
		return nil, err
	}
	if err := send.Err(); err != nil {
		return nil, err
	}
	if requireConnected {
		connected := r.conn.IsConnected()
		if err := send.Err(); err != nil {
			return nil, err
		}
		if !connected {
			return nil, nats.ErrDisconnected
		}
	}
	replies := make(chan *nats.Msg, nats.RequestChanLen)
	if err := send.Err(); err != nil {
		return nil, err
	}
	subscription, err := r.conn.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, err
	}
	defer endReplies(subscription, false)
	if err := send.Err(); err != nil {
		return nil, err
	}
	if err := r.conn.PublishRequest(contracts.AgentStreamControlSubject(sessionID), reply, body); err != nil {
		return nil, err
	}
	select {
	case answer := <-replies:
		if err := receive.Err(); err != nil {
			return nil, err
		}
		if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
			return nil, ErrNobodyListens
		}
		return answer.Data, nil
	case <-receive.Done():
		return nil, receive.Err()
	}
}

const (
	roleSendEndpoint = native.RoleServicePrefix + "send.dispatch."
	roleReadEndpoint = native.RoleServicePrefix + "read.dispatch."
)

// ErrNotRoleServiceEndpoint refuses a subject that Dispatch may not ask the role service on.
var ErrNotRoleServiceEndpoint = errors.New("the allowed endpoints are " + roleSendEndpoint + "<caller> and " +
	roleReadEndpoint + "<caller>, where <caller> is one subject token")

func roleServiceEndpoint(subject string) bool {
	for _, endpoint := range []string{roleSendEndpoint, roleReadEndpoint} {
		if caller, found := strings.CutPrefix(subject, endpoint); found {
			return native.ValidSubjectToken(caller)
		}
	}
	return false
}

// RoleServiceRequester asks one endpoint of the role service on a core connection of its own: the
// requester behind envoybus.RoleService. It is no Client, whose own JetStream requests could be
// refused beside a request and hide the server's refusal of it.
type RoleServiceRequester struct {
	conn    *nats.Conn
	subject string
}

// ConnectRoleServiceRequester refuses every subject but the two endpoints, then opens the
// connection in the background (Dial).
func ConnectRoleServiceRequester(name string, urls []string, environment func(string) (string, bool), inboxPrefix, subject string) (*RoleServiceRequester, error) {
	if !roleServiceEndpoint(subject) {
		return nil, fmt.Errorf("role service subject %q refused: %w", subject, ErrNotRoleServiceEndpoint)
	}
	conn, err := Dial(name, urls, environment, WithConnectInBackground(), WithSilentCutDetection(), WithInboxPrefix(inboxPrefix))
	if err != nil {
		return nil, err
	}
	return &RoleServiceRequester{conn: conn, subject: subject}, nil
}

// Close closes the connection.
func (r *RoleServiceRequester) Close() { r.conn.Close() }

// Request sends body once, waits until ctx ends for the connection and then for the first answer,
// and returns the reply subject it allocated, on an error too. A ctx with no deadline waits as long
// as RequestConfirmedOnConn does.
func (r *RoleServiceRequester) Request(ctx context.Context, body []byte) (reply string, answer *nats.Msg, err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, storedMessageWait)
		defer cancel()
	}
	request := &nats.Msg{Subject: r.subject, Reply: r.conn.NewInbox(), Data: body}
	for {
		if err := awaitConnectedFor(ctx, r.conn); err != nil {
			return request.Reply, nil, err
		}
		answer, err := requestOnItsReply(ctx, r.conn, request)
		if !sentNothingWhileDown(ctx, err) {
			return request.Reply, answer, namedOn(ctx, r.conn, err)
		}
	}
}

func requestOnItsReply(ctx context.Context, conn *nats.Conn, request *nats.Msg) (*nats.Msg, error) {
	var unowned *Client
	watch, read := readWithin(ctx, func() connWatch { return watchUnowned(conn) })
	if !read {
		return nil, unowned.unreadBeforeSend(ctx, conn)
	}
	replies, err := conn.SubscribeSync(request.Reply)
	if err != nil {
		return nil, unowned.refusedAtSend(request.Subject, err)
	}
	defer endReplies(replies, false)
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	unconfirmed := unowned.publishConfirmedOn(ctx, requestCtx, watch, request)
	if unconfirmed != nil && !errors.Is(unconfirmed, ErrPublishUnconfirmed) {
		return nil, unconfirmed
	}
	answer, err := replies.NextMsgWithContext(requestCtx)
	switch {
	case err == nil:
		return answer, nil
	case errors.Is(err, nats.ErrNoResponders):
		return nil, ErrNobodyListens
	case ctx.Err() != nil && unconfirmed != nil:
		return nil, fmt.Errorf("%w: %w", ctx.Err(), unconfirmed)
	}
	if lost, named := watch.lossOf(ctx, requestCtx, err); named {
		return nil, fmt.Errorf("bus: request to %q: %w", request.Subject, lost)
	}
	return nil, err
}
