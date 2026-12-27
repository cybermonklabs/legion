package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNobodyListens is the server's own answer to a request on a subject no client subscribes.
var ErrNobodyListens = errors.New("no responder listens on the request's subject")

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

// ReplyState says whether the answers to a RoleServiceRequester's requests can arrive.
type ReplyState string

const (
	RepliesNotConnected ReplyState = "not_connected" // before the first connection
	RepliesPending      ReplyState = "pending"       // connected once, with no probe settled yet
	RepliesConfirmed    ReplyState = "confirmed"     // the server took the last settled probe
	RepliesRefused      ReplyState = "refused"       // the server refused it
)

type roleReplies struct {
	state   ReplyState
	refusal error
	probed  connWatch
	changed chan struct{}
}

func (p roleReplies) settled() bool {
	return p.state == RepliesConfirmed || p.state == RepliesRefused
}

type repliesRefused struct{ refusal error }

func (e *repliesRefused) Error() string {
	return fmt.Sprintf("bus: not sent, since NATS refuses the subscription that the answer arrives on: %v", e.refusal)
}

func (e *repliesRefused) Is(target error) bool { return target == ErrPublishDenied }

func (e *repliesRefused) Unwrap() error { return e.refusal }

// RoleServiceRequester asks one endpoint of the role service on a core connection of its own: the
// requester behind envoybus.RoleService. It is no Client, whose own JetStream requests could be
// refused beside a request and hide the server's refusal of it.
//
// NATS answers no SUB, and reports a refused one only as an error of the connection. So on each
// connection the requester probes the reply prefix before any request goes out: it subscribes
// <prefix>.probe, flushes, and reads whether the connection's last error became the server's
// refusal of that subject. Another error in between hides a refusal, so the probe then runs again.
// A server that signs clients in through a callout fixes their rights at the sign-in, so only a new
// connection can end a refusal, and the requester opens one every roleRepliesReopenEvery.
type RoleServiceRequester struct {
	conn    *nats.Conn
	subject string
	probe   string
	clock   clock.Clock
	stop    context.CancelFunc
	ended   chan struct{}

	mu      sync.Mutex
	replies roleReplies
}

const roleRepliesReopenEvery = 30 * time.Second

// ConnectRoleServiceRequester refuses every subject but the two endpoints and every reply prefix
// that is no subject, the empty one included, then opens the connection in the background (Dial).
// WithClock gives the clock of the reopenings.
func ConnectRoleServiceRequester(name string, urls []string, environment func(string) (string, bool), inboxPrefix, subject string, options ...DialOption) (*RoleServiceRequester, error) {
	if !roleServiceEndpoint(subject) {
		return nil, fmt.Errorf("role service subject %q refused: %w", subject, ErrNotRoleServiceEndpoint)
	}
	if !validSubject(inboxPrefix) {
		return nil, fmt.Errorf("role service reply prefix %q refused: the role service answers under Dispatch's own reply prefix alone, so the connection needs that one", inboxPrefix)
	}
	options = append([]DialOption{WithConnectInBackground(), WithSilentCutDetection(), WithInboxPrefix(inboxPrefix)}, options...)
	conn, err := Dial(name, urls, environment, options...)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	r := &RoleServiceRequester{
		conn: conn, subject: subject, probe: inboxPrefix + ".probe", clock: parseConnectOptions(options).clock,
		stop: stop, ended: make(chan struct{}),
		replies: roleReplies{state: RepliesNotConnected, changed: make(chan struct{})},
	}
	go r.probeEachConnection(ctx)
	return r, nil
}

// Close closes the connection, ends each waiting call with ErrRequestLostWithConnection and returns
// once the requester's own goroutine has ended.
func (r *RoleServiceRequester) Close() {
	r.stop()
	r.conn.Close()
	<-r.ended
}

// ReplyState is the state of the replies and, where the server refuses them, its own words. A lost
// connection keeps the last settled state.
func (r *RoleServiceRequester) ReplyState() (ReplyState, string) {
	replies := r.readReplies()
	if replies.refusal == nil {
		return replies.state, ""
	}
	return replies.state, replies.refusal.Error()
}

// AwaitReplies returns nil once the state is RepliesConfirmed or RepliesRefused, ctx's error where
// ctx ends first, and ErrRequestLostWithConnection where the requester is closed first.
func (r *RoleServiceRequester) AwaitReplies(ctx context.Context) error {
	for {
		replies := r.readReplies()
		if replies.settled() {
			return nil
		}
		select {
		case <-replies.changed:
		case <-r.ended:
			return closedUnsent()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *RoleServiceRequester) readReplies() roleReplies {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.replies
}

func (r *RoleServiceRequester) setReplies(replies roleReplies) {
	replies.changed = make(chan struct{})
	r.mu.Lock()
	defer r.mu.Unlock()
	close(r.replies.changed)
	r.replies = replies
}

func closedUnsent() error {
	var unowned *Client
	return unowned.lostOrClosed(nats.ErrConnectionClosed, true)
}

func (r *RoleServiceRequester) probeEachConnection(ctx context.Context) {
	defer close(r.ended)
	for {
		if awaitConnected(ctx, r.conn) != nil || ctx.Err() != nil || r.conn.IsClosed() {
			return
		}
		watch := watchUnowned(r.conn)
		if connecting(r.conn) {
			continue
		}
		if r.readReplies().state == RepliesNotConnected {
			r.setReplies(roleReplies{state: RepliesPending})
		}
		refusal, settled := r.probeReplies(ctx, watch)
		if !settled {
			continue
		}
		state := RepliesConfirmed
		if refusal != nil {
			state = RepliesRefused
		}
		r.setReplies(roleReplies{state: state, refusal: refusal, probed: watch})
		r.awaitNextConnection(ctx, watch.life, state)
	}
}

func (r *RoleServiceRequester) probeReplies(ctx context.Context, watch connWatch) (refusal error, settled bool) {
	var unowned *Client
	probing, stopWatching := watch.bound(ctx)
	defer stopWatching()
	for {
		before := r.conn.LastError()
		subscription, err := r.conn.SubscribeSync(r.probe)
		if err != nil {
			return nil, false
		}
		err = unowned.flushWithin(probing, r.conn, flushWait)
		after := r.conn.LastError()
		_ = subscription.Unsubscribe()
		if err != nil {
			return nil, false
		}
		if sameError(after, before) {
			return nil, true
		}
		if refused, ok := readSubscriptionRefusal(after); ok && refused.subject == r.probe {
			return after, true
		}
	}
}

func (r *RoleServiceRequester) awaitNextConnection(ctx context.Context, life <-chan struct{}, state ReplyState) {
	var reopen <-chan time.Time
	if state == RepliesRefused {
		timer := r.clock.NewTimer(roleRepliesReopenEvery)
		defer timer.Stop()
		reopen = timer.C()
	}
	select {
	case <-life:
	case <-ctx.Done():
	case <-reopen:
		_ = r.conn.ForceReconnect()
	}
}

// Request sends body once, waits until ctx ends for the connection and its probe and then for the
// first answer, and returns the reply subject it allocated, on an error too. A ctx with no deadline
// waits as long as RequestConfirmedOnConn does. It publishes again only where the connection was
// down at the publish, which then sent nothing.
func (r *RoleServiceRequester) Request(ctx context.Context, body []byte) (reply string, answer *nats.Msg, err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, storedMessageWait)
		defer cancel()
	}
	request := &nats.Msg{Subject: r.subject, Reply: r.conn.NewInbox(), Data: body}
	for {
		watch, err := r.awaitConfirmed(ctx)
		if err != nil {
			return request.Reply, nil, err
		}
		answer, err := requestOnItsReply(ctx, watch, request)
		if !sentNothingWhileDown(ctx, err) {
			return request.Reply, answer, err
		}
	}
}

func (r *RoleServiceRequester) awaitConfirmed(ctx context.Context) (connWatch, error) {
	for {
		replies := r.readReplies()
		if life := followedLife(r.conn); replies.settled() && replies.probed.life == life && lifeCurrent(life) {
			if replies.refusal != nil {
				return connWatch{}, &repliesRefused{replies.refusal}
			}
			return replies.probed, nil
		}
		select {
		case <-replies.changed:
		case <-r.ended:
			return connWatch{}, closedUnsent()
		case <-ctx.Done():
			return connWatch{}, reconnectWaitEnded(ctx)
		}
	}
}

func requestOnItsReply(ctx context.Context, watch connWatch, request *nats.Msg) (*nats.Msg, error) {
	var unowned *Client
	maxPayload, read := readWithin(ctx, watch.conn.MaxPayload)
	if !read {
		return nil, reconnectWaitEnded(ctx)
	}
	if err := payloadTooLarge(int64(MessageBytes(request)), maxPayload); err != nil {
		return nil, err
	}
	replies, err := watch.conn.SubscribeSync(request.Reply)
	if err != nil {
		return nil, unowned.refusedAtSend(request.Subject, err)
	}
	defer endReplies(replies, false)
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	sent := unowned.publishConfirmedOn(ctx, requestCtx, watch, request)
	if errors.Is(sent, ErrRequestLostWithConnection) {
		return arrivedBefore(sent, replies)
	}
	if sent != nil && !errors.Is(sent, ErrPublishUnconfirmed) {
		return nil, sent
	}
	answer, err := replies.NextMsgWithContext(requestCtx)
	switch {
	case err == nil:
		return answer, nil
	case errors.Is(err, nats.ErrNoResponders):
		return nil, ErrNobodyListens
	case ctx.Err() != nil && sent != nil:
		return nil, fmt.Errorf("%w: %w", ctx.Err(), sent)
	}
	if lost, named := watch.lossOf(ctx, requestCtx, err); named {
		return arrivedBefore(fmt.Errorf("bus: request to %q: %w", request.Subject, lost), replies)
	}
	return nil, err
}

func arrivedBefore(lost error, replies *nats.Subscription) (*nats.Msg, error) {
	answer, err := replies.NextMsg(0)
	switch {
	case err == nil:
		return answer, nil
	case errors.Is(err, nats.ErrNoResponders):
		return nil, ErrNobodyListens
	default:
		return nil, lost
	}
}
