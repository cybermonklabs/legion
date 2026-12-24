package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// SessionAcker answers one pulled message (SessionMessage).
type SessionAcker interface {
	Ack() error
	InProgress() error
	NakWithDelay(delay time.Duration) error
}

// SessionMessage is one message a session consumer delivered: the stored message and its delivery.
type SessionMessage struct {
	Subject   string
	Header    nats.Header
	Data      []byte
	StreamSeq uint64
	Delivered uint64
	StoredAt  time.Time
	SessionAcker
}

// The pull requests of a SessionPull.
const (
	sessionPullBatch     = SessionConsumerMaxAckPending
	sessionPullExpires   = 30 * time.Second
	sessionPullHeartbeat = 15 * time.Second
	// SessionPullDrainWait is how long a caller that must not wait out a silent server -- a
	// listener that is stopping -- gives its pulls' hand-overs to end (Detach's ctx).
	SessionPullDrainWait       = time.Second
	sessionPullFlushBound      = 10 * time.Second
	sessionPullDrainPoll       = 10 * time.Millisecond
	sessionPullDroppedLogEvery = time.Minute
)

// ErrSessionPullStalled ends a pull (SessionPull.Next) that heard nothing from the server, no
// message and no heartbeat, for twice sessionPullHeartbeat.
var ErrSessionPullStalled = errors.New("bus: the session consumer's pull heard nothing from the server")

// ErrSessionPullReconnected ends a pull (SessionPull.Next) whose request the loss of its connection
// cut off: nats.go's report of the connection dropped - reconnecting (not a failed reconnect
// handshake's, connLife), disconnected or closed - or a
// connection event of the client (Client.ConnectionChanged) that found it lost: a reconnect in
// place, a close, or a connection dialled to replace a closed one (connWatch). The pull sends
// nothing more for that request. The server does not drop it with its connection: it keeps a
// waiting pull request while a subscription on its reply inbox is left, and the connection the
// request was sent on keeps its subscription until the server reads that connection's close, which
// a proxy or load balancer that keeps the server's end of the old connection open puts off, so the
// request can stand until it expires (sessionPullExpires). So the restart after such a pull does
// not keep a consumer the server still holds a waiting request for
// (SessionConsumers.RestartAtFloorDroppingRequests). A disconnect alone ends the pull, at nats.go's
// report of it rather than at the reconnect that follows or at the silence of twice
// sessionPullHeartbeat (ErrSessionPullStalled); its caller pulls again once the connection is
// back. On a running client the error is that client's ErrRequestLostWithConnection too, so the
// caller waits for the connection as it does after any request the loss cut off, holding nothing
// (Reconnected); a stopped client's pull ends with ErrSessionPullReconnected alone.
var ErrSessionPullReconnected = errors.New("bus: the session consumer's pull request was lost with its connection")

var errSessionPullLateConfirmation = errors.New("the inbox drain was not confirmed before nats.go's initial flush bound")

// SessionPull is a pull of one session consumer's messages, which arrive in stream order, except
// messages naked back to the server (Release), which arrive in the server's own order unless a
// restart at the ack floor (RestartAtFloor) came first. It sends the consumer's pull requests
// ($JS.API.CONSUMER.MSG.NEXT) itself, one at a time, each for sessionPullBatch messages, and the
// next once the server has delivered them all or the request expired, so starting it is one
// publish and no API call. The server answers on the pull's own inbox, which holds one
// subscription.
type SessionPull struct {
	watch                             connWatch
	sub                               *nats.Subscription
	sessionID, name, next, inbox, ack string
	request                           []byte
	logger                            *slog.Logger
	remaining                         int
	heartbeat                         time.Duration
	clock                             clock.Clock
	wake                              chan struct{}
	beforeWait                        func()
	detachMu                          sync.Mutex
	detachInitiated                   chan struct{}
	detachConfirmed                   bool
	detachDone                        bool
	detachReconnects                  uint64
	detachBegan                       time.Time
	detachErr                         error

	mu              sync.Mutex
	queue           []*nats.Msg
	heard           time.Time
	heardServer     time.Time
	serverHeard     bool
	droppedLoggedAt time.Time
	droppedHeld     int

	flushEnded     func(SessionPullFlushEnd)
	drainBegun     func()
	beforeNextPull func(sessionID string)

	drain func() error

	// observer is the SessionConsumers' pull observer when the pull started (SetPullObserver), nil
	// outside the listener's observation build; origin is the origin Pull's context carried
	// (WithPullOrigin), read only for an observer. requests counts the requests the pull has
	// published or tried to: a request its call's context ended before is not one. Only the
	// goroutine that calls Pull, then Next's, reads or writes requests.
	observer PullObserver
	origin   PullOrigin
	requests uint64
}

// PullOrigin names the relay run whose pull sends a session consumer's pull requests, as its
// observer is told of each (PullRequest): the session, the relay and its run, and the binding the
// run's relay started under, "" where the caller knows none. The caller puts it on the context it
// calls SessionConsumers.Pull with (WithPullOrigin), and the pull reads it there once.
type PullOrigin struct {
	SessionID string
	RelayID   string
	RunID     string
	BindID    string
}

// pullOriginKey is the context key WithPullOrigin stores a PullOrigin under.
type pullOriginKey struct{}

// WithPullOrigin is ctx carrying origin, which SessionConsumers.Pull reads from its context, once,
// for every request the pull sends; a context derived from the one returned, a call's timeout
// among them, carries it too. Only a pull with an observer reads it (SetPullObserver).
func WithPullOrigin(ctx context.Context, origin PullOrigin) context.Context {
	return context.WithValue(ctx, pullOriginKey{}, origin)
}

// PullOriginOf is the origin ctx carries (WithPullOrigin), and whether it carries one.
func PullOriginOf(ctx context.Context) (PullOrigin, bool) {
	origin, ok := ctx.Value(pullOriginKey{}).(PullOrigin)
	return origin, ok
}

// PullRequestKind says which of a pull's requests one is: the first, which Pull sends, or a
// renewal, which Next sends once the request before it was delivered in full or ended.
type PullRequestKind uint8

const (
	PullRequestFirst PullRequestKind = iota + 1
	PullRequestRenewal
)

// String is the kind's name: "first" or "renewal".
func (k PullRequestKind) String() string {
	switch k {
	case PullRequestFirst:
		return "first"
	case PullRequestRenewal:
		return "renewal"
	}
	return "unknown"
}

// PullRequest is one pull request ($JS.API.CONSUMER.MSG.NEXT) a pull sends, as its observer is
// told of it: the origin its Pull's context carried, the consumer it asks, the inbox the server
// answers it on, and its ordinal among the pull's requests, counting from 1 for the first, with
// its kind. A request the pull did not publish because its call's context ended first takes no
// ordinal, so the request sent after it takes the same one.
type PullRequest struct {
	Origin   PullOrigin
	Consumer string
	Inbox    string
	Ordinal  uint64
	Kind     PullRequestKind
}

// PullObserver hears each pull request a pull sends (SessionConsumers.SetPullObserver).
type PullObserver interface {
	// BeforeRequest is called before the pull publishes request, on the goroutine of the call
	// that sends it, under that call's context: Pull's for the first request, Next's for each
	// renewal. It may wait, until ctx ends at the latest, and the pull holds none of its locks
	// meanwhile. The pull reads ctx once it returns, and sends nothing on a context that ended.
	BeforeRequest(ctx context.Context, request PullRequest)
	// RequestSent is told of each publish of a request the pull made, and its result: nil once
	// nats.go took it, else the error the call that sent it answers. It is not told of a request
	// whose call's context ended before its publish.
	RequestSent(request PullRequest, err error)
}

// SessionPullFlushEnd is how a flush Detach sends after its drain's UNSUB ended, as a flush
// observer is told (SessionConsumers.SetFlushObserver). Detach sends one only before the drain's
// start plus sessionPullFlushBound.
type SessionPullFlushEnd int

const (
	// SessionPullFlushAnswered: the server answered, so it took the UNSUB. Detach counts the
	// answer as its confirmation only when it read it before the drain's start plus
	// sessionPullFlushBound.
	SessionPullFlushAnswered SessionPullFlushEnd = iota + 1
	// SessionPullFlushEndedByCaller: Detach's caller's context ended before the server answered.
	SessionPullFlushEndedByCaller
	// SessionPullFlushEndedOtherwise: anything else ended it before the server answered, such as
	// the confirmation-flush deadline (sessionPullFlushBound from the drain's start) or the
	// connection's close.
	SessionPullFlushEndedOtherwise
)

// String is the flush end's name, as a test's failure names it.
func (e SessionPullFlushEnd) String() string {
	switch e {
	case SessionPullFlushAnswered:
		return "answered"
	case SessionPullFlushEndedByCaller:
		return "ended by the caller's context"
	case SessionPullFlushEndedOtherwise:
		return "ended otherwise"
	}
	return "unknown"
}

// Pull starts pulling consumer name, sessionID's, on the connection, without reading it first: the
// first Next returns ErrSessionConsumerNotFound when the stream holds no such consumer. name is the
// one a consumer call answered (SessionConsumerStart.Name): s-<session id> in the fixed mode, the
// session's current session~<random> in the fresh mode, which carries no session id, so the caller
// names the session for the pull's lines. Pulled messages wait in the pull for Next. Release ends
// it and hands every one of them back to the server at once; Stop ends it and leaves them, so the
// server delivers each message it delivered and was not acked for again only once its ack wait
// has passed, or at a restart (RestartAtFloor). A pull started while the connection is down sends
// nothing and answers the loss at once, unsent, as every request of the session consumers' client
// does (withLossAtOnce, connForRequest). A pull whose ctx has already ended sends nothing either
// and answers ctx's error: its caller has given it up, and a request sent then would take messages
// into a pull nobody reads, each awaiting an ack until a release or a restart gives it back. A relay
// whose run lost its session during its restart is such a caller (cmd/listener's
// sessionRelays.restart): connForRequest reads only whether the connection is up, so its pull went
// on to take every message the consumer held, which its hand-over then gave back as a further
// delivery of each.
// With a pull observer set (SetPullObserver), the origin ctx carries (WithPullOrigin) is read
// here, once, for every request the pull sends.
func (s *SessionConsumers) Pull(ctx context.Context, sessionID, name string) (*SessionPull, error) {
	if !consumerNameToken(name) {
		return nil, fmt.Errorf("%w: consumer %q", ErrNoSessionConsumerName, name)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("bus: the pull of consumer %q sent no pull request, since its caller's context had ended (%v): %w", name, context.Cause(ctx), err)
	}
	if err := s.client.connForRequest(ctx); err != nil {
		return nil, err
	}
	request, err := json.Marshal(struct {
		Batch     int           `json:"batch"`
		Expires   time.Duration `json:"expires"`
		Heartbeat time.Duration `json:"idle_heartbeat"`
	}{Batch: sessionPullBatch, Expires: s.pullExpires, Heartbeat: s.pullHeartbeat})
	if err != nil {
		return nil, err
	}
	watch := s.client.watchConnection()
	conn := watch.conn
	s.pendingMu.Lock()
	flushEnded, drainBegun, observer, beforeNextPull := s.flushEnded, s.drainBegun, s.pullObserver, s.beforeNextPull
	s.pendingMu.Unlock()
	p := &SessionPull{
		watch: watch, sessionID: sessionID, name: name, next: consumerAPI("MSG.NEXT", name), inbox: conn.NewInbox(),
		ack: "$JS.ACK." + Stream + "." + name + ".", request: request, logger: s.logger, heartbeat: s.pullHeartbeat,
		clock: cmp.Or(s.pullClock, clock.Real()), wake: make(chan struct{}, 1), flushEnded: flushEnded, drainBegun: drainBegun, beforeNextPull: beforeNextPull,
		observer: observer,
	}
	if observer != nil {
		p.origin, _ = PullOriginOf(ctx)
	}
	if p.sub, err = conn.Subscribe(p.inbox, p.receive); err != nil {
		return nil, err
	}
	if err := p.pull(ctx); err != nil {
		p.Stop()
		return nil, err
	}
	return p, nil
}

func (p *SessionPull) receive(msg *nats.Msg) {
	status, _ := pullStatus(msg)
	if status == "" && !strings.HasPrefix(msg.Reply, p.ack) {
		p.drop(msg)
		return
	}
	p.mu.Lock()
	p.heard = p.clock.Now()
	p.heardServer, p.serverHeard = p.heard, true
	if status != pullStatusHeartbeat {
		p.queue = append(p.queue, msg)
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *SessionPull) drop(msg *nats.Msg) {
	now := p.clock.Now()
	p.mu.Lock()
	logLine := p.droppedLoggedAt.IsZero() || now.Sub(p.droppedLoggedAt) >= sessionPullDroppedLogEvery
	held := p.droppedHeld
	if logLine {
		p.droppedLoggedAt, p.droppedHeld = now, 0
	} else {
		p.droppedHeld++
	}
	p.mu.Unlock()
	if logLine {
		p.logger.Warn("session consumer pull dropped a message its consumer did not deliver: its reply is not the consumer's acknowledgement subject",
			slog.String("session_id", p.sessionID), slog.String("consumer", p.name), slog.String("reply", msg.Reply),
			slog.Int("held", held))
	}
}

const (
	pullStatusHeartbeat    = "100"
	pullStatusExpired      = "408"
	pullStatusConflict     = "409"
	pullStatusNoResponders = "503"
	pullLeadershipChange   = "Leadership Change"
)

func pullStatus(msg *nats.Msg) (status, description string) {
	if msg.Reply != "" {
		return "", ""
	}
	return msg.Header.Get("Status"), msg.Header.Get("Description")
}

func (p *SessionPull) pull(ctx context.Context) error {
	var request PullRequest
	if p.observer != nil {
		kind := PullRequestRenewal
		if p.requests == 0 {
			kind = PullRequestFirst
		}
		request = PullRequest{Origin: p.origin, Consumer: p.name, Inbox: p.inbox, Ordinal: p.requests + 1, Kind: kind}
		p.observer.BeforeRequest(ctx, request)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.requests++
	p.mu.Lock()
	p.heard = p.clock.Now()
	p.mu.Unlock()
	err := Reconnecting(p.watch.conn.PublishRequest(p.next, p.inbox, p.request))
	if p.observer != nil {
		p.observer.RequestSent(request, err)
	}
	if err != nil {
		return err
	}
	p.remaining = sessionPullBatch
	return nil
}

// Next returns the next message the pull holds, waiting for one until ctx ends. It returns
// ErrSessionConsumerNotFound once the stream holds no such consumer, ErrSessionPullReconnected
// once the connection the pull request was sent on is lost, and ErrSessionPullStalled once the
// server has sent nothing for twice sessionPullHeartbeat. A renewal it would send once ctx has
// ended is not sent (pull).
func (p *SessionPull) Next(ctx context.Context) (SessionMessage, error) {
	for {
		if p.remaining == 0 {
			if p.beforeNextPull != nil {
				p.beforeNextPull(p.sessionID)
			}
			if err := p.pull(ctx); err != nil {
				return SessionMessage{}, err
			}
		}
		msg, err := p.take(ctx)
		if err != nil {
			return SessionMessage{}, err
		}
		switch status, description := pullStatus(msg); {
		case status == "":
			p.remaining--
			return sessionMessageOf(msg)
		case status == pullStatusExpired, status == pullStatusConflict && description == pullLeadershipChange:
			p.remaining = 0
		case status == pullStatusNoResponders:
			return SessionMessage{}, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, p.name)
		default:
			return SessionMessage{}, fmt.Errorf("bus: pull of session consumer %s: %s %s", p.name, status, description)
		}
	}
}

func (p *SessionPull) take(ctx context.Context) (*nats.Msg, error) {
	for {
		p.mu.Lock()
		if len(p.queue) > 0 {
			msg := p.queue[0]
			p.queue[0] = nil
			p.queue = p.queue[1:]
			p.mu.Unlock()
			return msg, nil
		}
		stalled := p.heard.Add(2 * p.heartbeat).Sub(p.clock.Now())
		p.mu.Unlock()
		if p.watch.lost() {
			return nil, p.lostErr()
		}
		if stalled <= 0 {
			return nil, ErrSessionPullStalled
		}
		if p.beforeWait != nil {
			p.beforeWait()
		}
		timer := p.clock.NewTimer(stalled)
		select {
		case <-p.wake:
		case <-p.watch.life:
		case <-p.watch.changed:
		case <-timer.C():
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
		timer.Stop()
	}
}

func (p *SessionPull) lostErr() error {
	if c := p.watch.client; c != nil && !c.stopped() {
		return fmt.Errorf("%w: %w", ErrSessionPullReconnected, &connectionLost{client: c})
	}
	return ErrSessionPullReconnected
}

func sessionMessageOf(msg *nats.Msg) (SessionMessage, error) {
	meta, err := msg.Metadata()
	if err != nil {
		return SessionMessage{}, err
	}
	return SessionMessage{
		Subject:      msg.Subject,
		Header:       msg.Header,
		Data:         msg.Data,
		StreamSeq:    meta.Sequence.Stream,
		Delivered:    meta.NumDelivered,
		StoredAt:     meta.Timestamp,
		SessionAcker: sessionAck{msg},
	}, nil
}

type sessionAck struct{ msg *nats.Msg }

func (a sessionAck) Ack() error        { return Reconnecting(a.msg.Ack()) }
func (a sessionAck) InProgress() error { return Reconnecting(a.msg.InProgress()) }
func (a sessionAck) NakWithDelay(delay time.Duration) error {
	return Reconnecting(a.msg.NakWithDelay(delay))
}

// Stop ends the pull and leaves the messages it held and Next had not returned where they are:
// the server delivers each of them again once its ack wait (SessionConsumerAckWait) has passed.
// A caller that wants them back at once ends the pull with Release instead.
//
// On a live connection it waits, at most sessionPullStopFlush, for the server to confirm the
// unsubscribe (a flush), so the pull's inbox has no subscription left on this connection by the
// time Stop returns. nats-server drops a waiting pull request once no subscription on its reply
// subject is left (nats-server v2.15.1 server/consumer.go, nextWaiting and processWaiting), which
// is what lets the caller's restart keep a consumer with nothing awaiting an ack (RestartAtFloor)
// and pull again. Without the wait, the server could take a message stored after Stop for the old
// request while the unsubscribe was still on its way, and that message would wait out the
// consumer's ack wait. That happens after a reconnect in place, whose resend gave the old inbox a
// subscription on the new connection. The unsubscribe takes away that connection's subscription
// only: an earlier connection's stays at the server until it reads that connection's close, and a
// request of this pull can take a message until then, which is why the restart after a pull lost
// with its connection does not keep a consumer the server holds a waiting request for
// (SessionConsumers.RestartAtFloorDroppingRequests). On a connection that is down the unsubscribe
// only drops the subscription from the client, which then sends it to no server.
func (p *SessionPull) Stop() {
	_ = p.sub.Unsubscribe()
	if p.watch.conn.IsConnected() {
		_ = p.watch.conn.FlushTimeout(sessionPullStopFlush)
	}
}

const sessionPullStopFlush = 2 * time.Second

// HeardServer reports how long before now, on the pull's clock, the server last sent anything on
// the pull's inbox: a message its consumer delivered, a heartbeat or another status. It reports
// false while the server has sent nothing. Unlike the stall (take), it does not count the pull's
// own requests, which say only that the pull asked, not that the server answers. Detach's drain
// hands receive what nats.go still held, which marks the pull heard as it drains, so a caller that
// wants when the server last spoke before it gave the pull up asks before it detaches. The answer
// is a span on the pull's clock (SessionConsumers.pullClock), not a moment: a caller that reads
// another clock subtracts it from that clock's now, and never compares a moment of one clock with
// a moment of the other.
func (p *SessionPull) HeardServer() (time.Duration, bool) {
	p.mu.Lock()
	heard, ok := p.heardServer, p.serverHeard
	p.mu.Unlock()
	if !ok {
		return 0, false
	}
	return p.clock.Now().Sub(heard), true
}

// Connected reports whether the connection the pull's requests go out on is connected now. A
// caller asks before it detaches the pull (Detach): while nats.go reconnects that connection it
// sends no unsubscribe and keeps the subscription, which the reconnect subscribes again on the new
// connection, so a detach then takes no interest away at the server, and its drain fails however it
// ends: Detach reports the reconnect, or a drain the server did not confirm within the initial-flush
// bound (sessionPullFlushBound from the drain's start). That bound does not limit the wait for pending
// callbacks. A caller whose own context ends first is told so. That cancellation is not the drain's
// outcome. A later Detach resumes the drain.
func (p *SessionPull) Connected() bool { return p.watch.conn.IsConnected() }

// WaitConnected waits within ctx for the connection the pull's requests go out on while nats.go
// reconnects it, as a request on the client waits (Client.ensureConnWithContext), and reports
// whether that connection is connected once the wait ends: false when ctx ended first, and for a
// connection that was closed, which the client replaces and which never comes back.
func (p *SessionPull) WaitConnected(ctx context.Context) bool {
	return p.watch.client.ensureConnWithContext(ctx) == nil && p.Connected()
}

// Lost is what a caller that gave up waiting for the pull's connection (WaitConnected) waits out
// before it tries again (Reconnected): the pull's loss of its connection (lostErr), naming the
// running client whose reconnect subscribes the pull's inbox again. It is nil on a stopped client
// and once that connection was closed, since no reconnect subscribes a closed connection's inbox
// again. A read of the connection's state that cannot take nats.go's lock within ConnLockWait is
// treated as a loss, so a held reconnect handshake cannot hold the caller.
func (p *SessionPull) Lost() error {
	if c := p.watch.client; c == nil || c.stopped() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ConnLockWait)
	defer cancel()
	if closed, answered := readWithin(ctx, p.watch.conn.IsClosed); answered && closed {
		return nil
	}
	return p.lostErr()
}

// Detach takes the pull's subscription away on the connection it is on, without answering
// anything: nats-server drops a waiting pull request once no subscription on its reply subject is
// left (nats-server v2.15.1 server/consumer.go, nextWaiting and processWaiting), so with no other
// left, the server's next attempt to deliver on a request still standing for this pull drops that
// request. An earlier connection's subscription on the inbox stays until the server reads that
// connection's close: nats.go subscribes the inbox again on the new connection at a reconnect, and
// a detach there takes away only that new subscription, so after a reconnect in place a request of
// this pull can still take a message (SessionConsumers.RestartAtFloorDroppingRequests). A caller
// that holds messages of this pull's consumer elsewhere -- a relay holding frames it published --
// detaches first, so that naking those does not deliver them straight back into the pull it is
// giving up, from where they reach the next owner only once Release naks them again, as a further
// delivery and out of stream order. Release detaches by itself, so a caller that only returns what
// the pull holds needs this not at all.
//
// The first call begins the drain of the pull's inbox subscription, and no call drains it again.
// Each call then waits under its own ctx: for the first Drain call to return before it can flush,
// for the server to confirm the drain's UNSUB, which a call after a confirmed flush does not ask
// again, and for nats.go to end the drain. A call whose ctx ends first returns that ctx's cause,
// and the next call resumes where it stopped: a caller's cancellation is that caller's answer,
// never the pull's. The call that began the drain flushes whatever its ctx; a later call whose ctx
// has already ended sends no flush. Once nats.go has ended the drain, its outcome is the pull's:
// the first call to reach it records it, and every call after that one answers it. A caller that
// gives no deadline can wait indefinitely for pending callbacks. nats.go bounds only the drain's
// initial flush (10 s in nats.go v1.55.0, ended at once when the link drops). Its subsequent loop
// waits for pending callbacks with no deadline of its own. A relay's hand-over and its deferred
// detach of a pull it kept (cmd/listener, sessionRelays.handOverCtx) both wait without a deadline
// until a stop. Every flush of Detach ends by the drain's start plus that initial-flush bound
// (sessionPullFlushBound), whatever its caller's deadline. No call flushes once that bound has
// passed: nats.go may then have removed the subscription without the server's answer and dropped
// deliveries sent to the inbox. A later answer cannot confirm the drain safely. Detach reports
// the missing timely confirmation on a link that stopped answering or across a reconnect: the
// server may still deliver into the inbox, or nats.go may have dropped a delivery, and what it
// delivers there is not returned. It also reports a closed connection: an invalid subscription on
// that connection does not prove nats.go handed over every message it held unread.
func (p *SessionPull) Detach(ctx context.Context) error {
	p.detachMu.Lock()
	if p.detachDone {
		err := p.detachErr
		p.detachMu.Unlock()
		return err
	}
	begins := p.detachInitiated == nil
	if begins {
		p.detachInitiated = make(chan struct{})
		p.detachReconnects = p.watch.conn.Stats().Reconnects
		p.detachBegan = time.Now()
	}
	initiated := p.detachInitiated
	p.detachMu.Unlock()
	if begins {
		var err error
		if p.drain != nil {
			err = p.drain()
		} else {
			err = p.sub.Drain()
		}
		if err != nil {
			p.Stop()
			err = p.detachEnded(fmt.Errorf("bus: the inbox subscription of the pull of consumer %q could not be drained, so the messages nats.go held unread are lost: %w", p.name, err))
			close(initiated)
			return err
		}
		close(initiated)
		if p.drainBegun != nil {
			p.drainBegun()
		}
	} else {
		select {
		case <-initiated:
		case <-ctx.Done():
		}
	}
	p.detachMu.Lock()
	if p.detachDone {
		err := p.detachErr
		p.detachMu.Unlock()
		return err
	}
	confirmed, reconnects, began := p.detachConfirmed, p.detachReconnects, p.detachBegan
	p.detachMu.Unlock()
	bound := began.Add(sessionPullFlushBound)
	var flushErr error
	if !confirmed && (begins || ctx.Err() == nil) {
		if time.Now().Before(bound) {
			flushErr = p.flushWithin(ctx, bound)
		}
		if flushErr == nil && !time.Now().Before(bound) {
			flushErr = fmt.Errorf("%w: nats.go's initial flush bound, %s from the drain's start, passed before Detach read the server's answer. After that bound, nats.go may remove the inbox subscription without that answer and drop later deliveries", errSessionPullLateConfirmation, sessionPullFlushBound)
		}
		if flushErr == nil {
			p.detachMu.Lock()
			p.detachConfirmed = true
			p.detachMu.Unlock()
			confirmed = true
		}
	}
	tick := time.NewTicker(sessionPullDrainPoll)
	defer tick.Stop()
	for p.sub.IsValid() && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	if ctx.Err() != nil && (!confirmed || p.sub.IsValid()) {
		if !confirmed {
			return fmt.Errorf("bus: the server had not confirmed the end of the inbox subscription of the pull of consumer %q when its caller stopped waiting (%w), so it may still deliver into it, and what nats.go still held there is not returned", p.name, context.Cause(ctx))
		}
		return fmt.Errorf("bus: the drain of the inbox subscription of the pull of consumer %q had not ended when its caller stopped waiting (%w), so what nats.go still held there is not returned", p.name, context.Cause(ctx))
	}
	switch {
	case !confirmed:
		return p.detachEnded(fmt.Errorf("bus: the server did not confirm the end of the inbox subscription of the pull of consumer %q, so it may still deliver into it what is then not returned: %w", p.name, flushErr))
	case p.watch.conn.Stats().Reconnects != reconnects:
		return p.detachEnded(fmt.Errorf("bus: the connection of the pull of consumer %q reconnected while its inbox subscription drained, so the server may still deliver into it what is then not returned", p.name))
	case p.watch.conn.IsClosed():
		return p.detachEnded(fmt.Errorf("bus: the connection of the pull of consumer %q closed before its inbox subscription's drain could be confirmed complete, so messages nats.go held unread may not be returned: %w", p.name, nats.ErrConnectionClosed))
	}
	return p.detachEnded(nil)
}

func (p *SessionPull) detachEnded(err error) error {
	p.detachMu.Lock()
	if !p.detachDone {
		p.detachDone, p.detachErr = true, err
	}
	err = p.detachErr
	p.detachMu.Unlock()
	return err
}

func (p *SessionPull) flushWithin(ctx context.Context, bound time.Time) error {
	bounded, cancel := context.WithDeadline(ctx, bound)
	defer cancel()
	err := p.watch.conn.FlushWithContext(bounded)
	if p.flushEnded != nil {
		p.flushEnded(flushEndOf(ctx, err))
	}
	return err
}

func flushEndOf(caller context.Context, err error) SessionPullFlushEnd {
	switch {
	case err == nil:
		return SessionPullFlushAnswered
	case caller.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return SessionPullFlushEndedByCaller
	}
	return SessionPullFlushEndedOtherwise
}

// Release ends the pull and returns to the server, at once, every message it holds that Next did
// not read, and reports how many it returned. It detaches the pull (Detach, under ctx) before it
// naks any of them, so the server has no interest of this pull's on its connection left to deliver
// them back into; a subscription an earlier connection left at the server still counts (Detach).
// The consumer's next pull is delivered those messages at once rather than after
// SessionConsumerAckWait, in the server's own order; a restart of the consumer at its ack floor
// (RestartAtFloor) delivers them in stream order.
//
// Its error carries both halves of what can go wrong: the detach, and the naks, as how many of
// them failed and the first of their errors. Every message is tried whatever the others did.
func (p *SessionPull) Release(ctx context.Context) (int, error) {
	detachErr := p.Detach(ctx)
	p.mu.Lock()
	queue := p.queue
	p.queue = nil
	p.mu.Unlock()
	held := make([]SessionAcker, 0, len(queue))
	for _, msg := range queue {
		if status, _ := pullStatus(msg); status != "" {
			continue
		}
		held = append(held, sessionAck{msg})
	}
	returned, nakErr := ReturnMessages(fmt.Sprintf("the pull of consumer %q", p.name), held)
	return returned, errors.Join(detachErr, nakErr)
}

// ReturnMessages naks every one of ackers with no delay, so the server delivers those messages
// again at once rather than once the consumer's ack wait (SessionConsumerAckWait) has passed, and
// reports how many of them it returned. Every message is tried whatever the others did. whose is
// the phrase the error names the holder of the messages by -- a consumer's pull, a session's
// relay -- so that the two halves of one hand-over read apart in a log; the error carries the
// package's own prefix itself, so no caller spells it.
//
// The naks of one hand-over fail together, since the connection is closed or nats.go is
// reconnecting it (ErrReconnecting), so a failure is one error naming how many failed and the
// first of their errors rather than up to SessionConsumerMaxAckPending copies of that one error.
func ReturnMessages(whose string, ackers []SessionAcker) (int, error) {
	returned, failed := 0, 0
	var firstErr error
	for _, acker := range ackers {
		if err := acker.NakWithDelay(0); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		returned++
	}
	if failed > 0 {
		return returned, fmt.Errorf("bus: %s could not return %d of the messages it held; the first failed with: %w", whose, failed, firstErr)
	}
	return returned, nil
}
