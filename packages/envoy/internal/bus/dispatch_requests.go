package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNobodyListens is the server's own answer to a role service request on a subject no client
// subscribes. It is not ErrNoResponders, which a room request answers.
var ErrNobodyListens = errors.New("no responder listens on the request's subject")

// ErrRequestLimitPassed is the answer to a role service request that its caller's limit kept back.
var ErrRequestLimitPassed = errors.New("the limit of the request had passed before it was sent")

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
	state      ReplyState
	refusal    error
	probed     connWatch
	maxPayload int64
	changed    chan struct{}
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

type roleRequestInDoubt struct {
	subject      string
	ended, doubt error
}

func (e *roleRequestInDoubt) Error() string {
	return fmt.Sprintf("bus: request to %q: no answer, and it may have been taken: %v: %v", e.subject, e.ended, e.doubt)
}

func (e *roleRequestInDoubt) Unwrap() error { return e.ended }

// ServerRefusal gives the server's own words where err, an error of RoleServiceRequester.Request,
// holds its refusal of a send or of the subscription that the answer arrives on. Beside ctx's own
// error the refusal can be another request's, so errors.Is does not find it there.
func ServerRefusal(err error) (words string, refused bool) {
	if inDoubt, ok := errors.AsType[*roleRequestInDoubt](err); ok {
		err = inDoubt.doubt
	}
	if denied, ok := errors.AsType[*publishDenied](err); ok {
		return denied.violation.Error(), true
	}
	if uncertain, ok := errors.AsType[*publishUncertain](err); ok {
		return uncertain.violation.Error(), true
	}
	if replies, ok := errors.AsType[*repliesRefused](err); ok {
		return replies.refusal.Error(), true
	}
	return "", false
}

type roleClientClosed struct{}

func (roleClientClosed) Error() string { return "bus: the role service client is closed" }

func (roleClientClosed) Is(target error) bool { return target == ErrRoomsClosed }

type roleSends struct {
	mu       sync.Mutex
	begun    uint64
	onTheWay int
	unread   uint64
}

type roleSend struct {
	turn  uint64
	alone bool
}

func (s *roleSends) begin() roleSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	alone := s.onTheWay == 0 && s.unread == 0
	s.begun++
	s.onTheWay++
	return roleSend{turn: s.begun, alone: alone}
}

func (s *roleSends) end(send roleSend, verdictRead bool) (alone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onTheWay--
	switch {
	case !verdictRead:
		s.unread = s.begun
	case send.turn > s.unread:
		s.unread = 0
	}
	return send.alone && s.begun == send.turn
}

// RoleServiceRequester asks one endpoint of the role service on a core connection of its own: the
// requester behind envoybus.RoleService. It is no Client, whose own JetStream requests could be
// refused beside a request and hide the server's refusal of it.
//
// NATS answers no SUB, and reports a refused one only as an error of the connection. So on each
// connection the requester probes the reply prefix before it lets a request out: it subscribes
// <prefix>.probe, flushes, and reads whether the connection's last error became the server's
// refusal of that subject. Another error in between hides a refusal, so the probe then runs again.
// A request already let out that meets a reconnect can go out before the new connection's probe, and
// without an answer it then ends with ErrRequestLostWithConnection or ctx's error.
// A server that signs clients in through a callout fixes their rights at the sign-in, so only a new
// connection can end a refusal, and the requester opens one every refusedRepliesReopenEvery.
//
// The server's refusal of a publish names its subject and no request, and it comes before the answer
// to a flush after that publish. So a send is on its way until such a flush is answered, its own or a
// later send's, and a request takes a refusal for its own only where no other send was on its way
// beside it. A request that cannot tell waits for its answer.
//
// nats.go closes a connection for good on a server error that it does not know. The requester then
// dials another one.
type RoleServiceRequester struct {
	dial        func() (*nats.Conn, error)
	subject     string
	inboxPrefix string
	clock       clock.Clock
	running     context.Context
	stop        context.CancelFunc
	ended       chan struct{}
	sends       roleSends

	mu           sync.Mutex
	replies      roleReplies
	wasConfirmed bool
}

const (
	refusedRepliesReopenEvery = 30 * time.Second
	roleWriteDeadline         = 5 * time.Second
)

// ConnectRoleServiceRequester refuses every subject but the two endpoints and every reply prefix
// that is no subject, the empty one included, then opens the connection in the background (Dial). The
// connection logs no refused publish: Request answers each one, and its caller says how often.
// WithClock gives the clock of the reopenings.
func ConnectRoleServiceRequester(name string, urls []string, environment func(string) (string, bool), inboxPrefix, subject string, options ...DialOption) (*RoleServiceRequester, error) {
	if !roleServiceEndpoint(subject) {
		return nil, fmt.Errorf("role service subject %q refused: %w", subject, ErrNotRoleServiceEndpoint)
	}
	if !validSubject(inboxPrefix) {
		return nil, fmt.Errorf("role service reply prefix %q refused: the role service answers under Dispatch's own reply prefix alone, so the connection needs that one", inboxPrefix)
	}
	options = append([]DialOption{WithConnectInBackground(), WithSilentCutDetection(), WithWriteDeadline(roleWriteDeadline), WithInboxPrefix(inboxPrefix), WithPublishRefusalsUnlogged()}, options...)
	dial := func() (*nats.Conn, error) { return Dial(name, urls, environment, options...) }
	conn, err := dial()
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	r := &RoleServiceRequester{
		dial: dial, subject: subject, inboxPrefix: inboxPrefix, clock: parseConnectOptions(options).clock,
		running: ctx, stop: stop, ended: make(chan struct{}),
		replies: roleReplies{state: RepliesNotConnected, changed: make(chan struct{})},
	}
	go r.keepConnection(ctx, conn)
	return r, nil
}

// Close ends each waiting call with ErrRequestLostWithConnection at once, closes the connection and
// returns once the requester's own goroutine has ended. It waits for nats.go's connection lock, which
// a dial or a handshake holds for up to connectTimeout each and a stalled write for roleWriteDeadline,
// so a caller at its exit bounds it.
func (r *RoleServiceRequester) Close() {
	r.stop()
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

// WasConfirmed says whether the state was RepliesConfirmed at any time. ReplyState answers the last
// state alone, so its caller can miss one that a refusal followed.
func (r *RoleServiceRequester) WasConfirmed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wasConfirmed
}

// MaxPayload is the server's limit for one message as the last probed connection had it, or 0 before
// the first probe. It takes no lock of nats.go's, which a handshake can hold for seconds.
func (r *RoleServiceRequester) MaxPayload() int64 { return r.readReplies().maxPayload }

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
		case <-r.running.Done():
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
	r.wasConfirmed = r.wasConfirmed || replies.state == RepliesConfirmed
}

func closedUnsent() error {
	var unowned *Client
	return unowned.lostOrClosed(nats.ErrConnectionClosed, true)
}

func (r *RoleServiceRequester) keepConnection(ctx context.Context, conn *nats.Conn) {
	defer close(r.ended)
	for {
		if conn != nil {
			r.probeEachConnection(ctx, conn)
			conn.Close()
		}
		if r.clock.Sleep(ctx, connectRetryWait) != nil {
			return
		}
		var err error
		if conn, err = r.dial(); err != nil {
			r.setReplies(roleReplies{state: RepliesRefused, refusal: err})
		}
	}
}

func (r *RoleServiceRequester) probeEachConnection(ctx context.Context, conn *nats.Conn) {
	for {
		if awaitConnected(ctx, conn) != nil || ctx.Err() != nil || conn.IsClosed() {
			return
		}
		watch := watchUnowned(conn)
		if connecting(conn) {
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
		r.setReplies(roleReplies{state: state, refusal: refusal, probed: watch, maxPayload: conn.MaxPayload()})
		r.awaitNextConnection(ctx, watch, state)
	}
}

func (r *RoleServiceRequester) probeReplies(ctx context.Context, watch connWatch) (refusal error, settled bool) {
	conn, probe := watch.conn, r.inboxPrefix+".probe"
	probing, stopWatching := watch.bound(ctx)
	defer stopWatching()
	for {
		before := conn.LastError()
		subscription, err := conn.SubscribeSync(probe)
		if err != nil {
			return nil, false
		}
		err = flushWithin(probing, clock.Real(), conn, flushWait)
		after := conn.LastError()
		_ = subscription.Unsubscribe()
		if err != nil {
			return nil, false
		}
		if errors.Is(after, nats.ErrMaxSubscriptionsExceeded) {
			return after, true
		}
		if SameError(after, before) {
			return nil, true
		}
		if refused, ok := readSubscriptionRefusal(after); ok && refused.subject == probe {
			return after, true
		}
	}
}

func (r *RoleServiceRequester) awaitNextConnection(ctx context.Context, watch connWatch, state ReplyState) {
	var reopen <-chan time.Time
	if state == RepliesRefused {
		timer := r.clock.NewTimer(refusedRepliesReopenEvery)
		defer timer.Stop()
		reopen = timer.C()
	}
	select {
	case <-watch.life:
	case <-ctx.Done():
	case <-reopen:
		_ = watch.conn.ForceReconnect()
	}
}

// Request sends body once, waits until ctx ends for the connection and its probe and then for the
// first answer, and returns the reply subject it allocated, on an error too. A ctx with no deadline
// waits as long as RequestConfirmedOnConn does. It publishes again only where the connection was
// down at the publish, which then sent nothing.
//
// It ends with ctx even while nats.go holds its connection lock (see Close). A publish that waits for
// that lock when ctx ends can still go out, so the caller never changes body.
//
// Its error matches exactly one of these. The role service has not taken the request under
// ErrPublishDenied, ErrTooLarge, ErrNobodyListens, ErrReconnecting (ctx ended before the request could
// go out), ErrRequestLimitPassed (limitPassed held right before the publish) and ErrRoomsClosed (made
// after Close). It may have taken it under ctx's own error and
// ErrRequestLostWithConnection.
func (r *RoleServiceRequester) Request(ctx context.Context, body []byte, limitPassed func() bool) (reply string, answer *nats.Msg, err error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, storedMessageWait)
		defer cancel()
	}
	request := &nats.Msg{Subject: r.subject, Reply: r.inboxPrefix + "." + nuid.Next(), Data: body}
	select {
	case <-r.ended:
		return request.Reply, nil, roleClientClosed{}
	default:
	}
	for {
		watch, err := r.awaitConfirmed(ctx)
		if err != nil {
			return request.Reply, nil, err
		}
		var doubt atomic.Pointer[error]
		answer, err := r.requestUntilClose(ctx, watch, request, limitPassed, &doubt)
		if !sentNothingWhileDown(ctx, err) {
			return request.Reply, answer, roleRequestError(ctx, request.Subject, err, doubt.Load())
		}
	}
}

func roleRequestUnsent(ctx context.Context) error {
	return fmt.Errorf("bus: %w: %v", ErrReconnecting, ctx.Err())
}

func roleRequestError(ctx context.Context, subject string, err error, doubt *error) error {
	var unowned *Client
	ended := ctx.Err()
	if deadline, bounded := ctx.Deadline(); ended == nil && bounded && !time.Now().Before(deadline) {
		ended = context.DeadlineExceeded
	}
	switch {
	case err == nil, errors.Is(err, ErrPublishDenied), errors.Is(err, ErrTooLarge), errors.Is(err, ErrNobodyListens),
		errors.Is(err, ErrRequestLostWithConnection), errors.Is(err, ErrRequestLimitPassed):
		return err
	case ended != nil && errors.Is(err, ErrReconnecting):
		return roleRequestUnsent(ctx)
	case ended != nil && doubt != nil:
		return &roleRequestInDoubt{subject: subject, ended: ended, doubt: *doubt}
	case ended != nil:
		return fmt.Errorf("bus: request to %q: no answer, and it may have been taken: %w", subject, ended)
	default:
		return fmt.Errorf("bus: request to %q: %w", subject, unowned.lostOrClosed(err, false))
	}
}

func (r *RoleServiceRequester) awaitConfirmed(ctx context.Context) (connWatch, error) {
	for {
		replies := r.readReplies()
		if life := followedLife(replies.probed.conn); life != nil && replies.probed.life == life && lifeCurrent(life) {
			if replies.refusal != nil {
				return connWatch{}, &repliesRefused{replies.refusal}
			}
			return replies.probed, nil
		}
		select {
		case <-replies.changed:
		case <-r.running.Done():
			return connWatch{}, closedUnsent()
		case <-ctx.Done():
			return connWatch{}, roleRequestUnsent(ctx)
		}
	}
}

func (r *RoleServiceRequester) requestUntilClose(ctx context.Context, watch connWatch, request *nats.Msg, limitPassed func() bool, doubt *atomic.Pointer[error]) (*nats.Msg, error) {
	asking, stopAsking := context.WithCancel(ctx)
	defer stopAsking()
	defer context.AfterFunc(r.running, stopAsking)()
	answer, _, err := Bounded(asking, nil, func() (*nats.Msg, error) {
		return r.requestOnItsReply(asking, watch, request, limitPassed, doubt)
	})
	return answer, err
}

func (r *RoleServiceRequester) requestOnItsReply(ctx context.Context, watch connWatch, request *nats.Msg, limitPassed func() bool, doubt *atomic.Pointer[error]) (*nats.Msg, error) {
	var unowned *Client
	if err := payloadTooLarge(int64(MessageBytes(request)), watch.conn.MaxPayload()); err != nil {
		return nil, err
	}
	replies, err := watch.conn.ChanSubscribe(request.Reply, make(chan *nats.Msg, nats.RequestChanLen))
	if err != nil {
		return nil, unowned.refusedAtSend(request.Subject, err)
	}
	defer endReplies(replies, false)
	if !lifeCurrent(watch.life) {
		return nil, unowned.unsentAtLoss(ctx, watch.conn, request.Subject)
	}
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	if limitPassed != nil && limitPassed() {
		return nil, ErrRequestLimitPassed
	}
	send := r.sends.begin()
	sent := unowned.publishConfirmedOn(ctx, requestCtx, watch, request)
	denied, unconfirmed := errors.Is(sent, ErrPublishDenied), errors.Is(sent, ErrPublishUnconfirmed)
	if denied || unconfirmed {
		doubt.Store(&sent)
	}
	alone := r.sends.end(send, sent == nil || denied || unconfirmed)
	if uncertain, ok := errors.AsType[*publishUncertain](sent); ok && alone {
		sent, denied, unconfirmed = deniedPublishError(uncertain.subject, uncertain.violation), true, false
	}
	switch {
	case sent == nil, unconfirmed, denied && !alone:
	case errors.Is(sent, ErrRequestLostWithConnection):
		return arrivedBefore(sent, replies)
	default:
		return nil, sent
	}
	answer, err := replies.NextMsgWithContext(requestCtx)
	switch {
	case err == nil:
		return answer, nil
	case errors.Is(err, nats.ErrNoResponders):
		return nil, ErrNobodyListens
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
