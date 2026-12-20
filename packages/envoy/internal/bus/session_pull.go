// A pull of one session consumer's messages (SessionConsumers.Pull): the pull requests it sends,
// the messages it hands its caller and how each is answered.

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
	// Ack removes the message from the consumer: it is done.
	Ack() error
	// InProgress restarts the message's ack wait.
	InProgress() error
	// NakWithDelay has the server deliver the message again once delay has passed.
	NakWithDelay(delay time.Duration) error
}

// SessionMessage is one message a session consumer delivered: the stored message and its delivery.
type SessionMessage struct {
	// Subject is the subject the message was stored on.
	Subject string
	Header  nats.Header
	Data    []byte
	// StreamSeq is the message's stream sequence.
	StreamSeq uint64
	// Delivered is how many times the consumer has delivered the message, this time included.
	Delivered uint64
	// StoredAt is when the stream stored the message.
	StoredAt time.Time
	SessionAcker
}

// The pull requests of a SessionPull.
const (
	// sessionPullBatch is how many messages one pull request asks for: the consumer's
	// MaxAckPending, the most it delivers before an ack anyway.
	sessionPullBatch = SessionConsumerMaxAckPending
	// sessionPullExpires is how long a pull request waits at the server; the pull sends the next
	// once it expires.
	sessionPullExpires = 30 * time.Second
	// sessionPullHeartbeat is how often the server signals a pull request that waits with nothing
	// to deliver. A pull that hears nothing from the server for twice as long ends with
	// ErrSessionPullStalled.
	sessionPullHeartbeat = 15 * time.Second
	// SessionPullDrainWait is how long a caller that must not wait out a silent server -- a
	// listener that is stopping -- gives its pulls' hand-overs to end (Detach's ctx).
	SessionPullDrainWait = time.Second
	// sessionPullFlushBound is nats.go's own bound on a flush (Conn.Flush, 10 s in nats.go
	// v1.55.0). It bounds the drain's initial flush (checkDrained), not the subsequent wait for
	// pending callbacks, which has no deadline of its own. Every flush of Detach ends by the
	// drain's start plus this bound, whatever its caller's deadline. Detach counts no answer read
	// from then on as the server's confirmation.
	sessionPullFlushBound = 10 * time.Second
	// sessionPullDrainPoll is how often Detach reads whether the pull's inbox subscription has
	// gone invalid. Completion requires timely confirmation and no close or reconnect;
	// invalidation alone does not prove nats.go handed over every unread message.
	// It uses the same 10 ms interval as the connection's own drain (Client.drainDeliveries).
	// nats.go's subscription drain flushes once, then checks pending callbacks between 100 ms sleeps.
	sessionPullDrainPoll = 10 * time.Millisecond
	// sessionPullDroppedLogEvery is how often a pull writes its line for a message on its inbox
	// that its consumer did not deliver (SessionPull.receive): the first, then at most one a
	// minute, each saying how many it held back since the line before.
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
// nothing more for that request. The server drops a waiting pull request only when no
// subscription on its reply inbox is left, or at its expiry: for the connection the request was
// sent on, that subscription goes when the server reads that connection's close, which a proxy or
// load balancer that keeps the server's end of the old connection open puts off, so the request
// can stand until it expires (sessionPullExpires). Such a pull reports its connection event
// (SessionPull.ConnectionEvent), and the step that follows it fences the consumer before it
// restarts it or gives back what the pull held (SessionConsumers.Fence), so a message is not
// handed to that request. A disconnect alone ends the pull, at nats.go's
// report of it rather than at the reconnect that follows or at the silence of twice
// sessionPullHeartbeat (ErrSessionPullStalled); its caller pulls again once the connection is
// back. On a running client the error is that client's ErrRequestLostWithConnection too, so the
// caller waits for the connection as it does after any request the loss cut off, holding nothing
// (Reconnected); a stopped client's pull ends with ErrSessionPullReconnected alone.
var ErrSessionPullReconnected = errors.New("bus: the session consumer's pull request was lost with its connection")

// ErrSessionConsumerDeleted is matched by the error of a pull whose request the server ended with
// its consumer-deleted answer (409 Consumer Deleted): something deleted the consumer under the
// pull. The error is a *SessionConsumerDeletedError.
var ErrSessionConsumerDeleted = errors.New("bus: the session consumer was deleted under its pull")

// SessionConsumerDeletedError is the error of a pull whose consumer was deleted under it
// (ErrSessionConsumerDeleted): the consumer's name and its creation time as the pull's
// SessionConsumers last read it before the pull started, zero where it read none. The server's
// answer names no remover, so the relay reads the session's repair claims against that creation
// time (SessionConsumers.WarnDeletedUnderClaim).
type SessionConsumerDeletedError struct {
	Consumer string
	Created  time.Time
}

func (e *SessionConsumerDeletedError) Error() string {
	return fmt.Sprintf("%v: %s", ErrSessionConsumerDeleted, e.Consumer)
}

func (e *SessionConsumerDeletedError) Unwrap() error { return ErrSessionConsumerDeleted }

// errSessionPullLateConfirmation identifies a drain whose initial-flush bound passed
// before Detach read the server's answer. Pending callbacks have no such deadline.
var errSessionPullLateConfirmation = errors.New("the inbox drain was not confirmed before nats.go's initial flush bound")

// SessionPull is a pull of one session consumer's messages, which arrive in stream order, except
// messages naked back to the server (Release), which arrive in the server's own order unless a
// restart at the ack floor (RestartAtFloor) came first. It sends the consumer's pull requests
// ($JS.API.CONSUMER.MSG.NEXT) itself, one at a time, each for sessionPullBatch messages, and the
// next once the server has delivered them all or the request expired, so starting it is one
// publish and no API call. The server answers on the pull's own inbox, which holds one
// subscription.
type SessionPull struct {
	// watch follows the connection the pull's requests go out on, through nats.go's reports of that
	// connection's status (connWatch.life) and the SessionConsumers' client's connection events
	// (Client.ConnectionChanged), to tell a request the pull's connection still carries from one
	// the connection's loss cut off (connWatch.lostRequest). Only Next's goroutine reads or replaces
	// its channel (take).
	watch connWatch
	sub   *nats.Subscription
	// sessionID is the session whose consumer it pulls; name is the consumer's, next its pull
	// request subject, inbox the subject the server answers on, ack the start of the
	// acknowledgement subject the server gives each message the consumer delivers, and request the
	// pull request's body.
	sessionID, name, next, inbox, ack string
	request                           []byte
	// created is the consumer's creation time as its SessionConsumers last read it when the pull
	// started, zero where it read none, which a consumer-deleted error carries.
	created time.Time
	// logger is the logger of the SessionConsumers that started it.
	logger *slog.Logger
	// remaining is how many messages the pull request in flight may still deliver; 0 when none is.
	// Only Next reads or writes it.
	remaining int
	// heartbeat is the pull requests' idle heartbeat (sessionPullHeartbeat).
	heartbeat time.Duration
	// clock is what heard and heardServer are read on, the stall timed by (take), the span
	// HeardServer answers measured on and the minute of the line for a dropped message read on
	// (drop): SessionConsumers.pullClock, or the real clock where that is nil.
	clock clock.Clock
	// wake holds a token once receive has queued a message for Next.
	wake chan struct{}
	// beforeWait, when not nil, runs in take once it has read the watch and before it waits, the
	// moment where a loss that lands is one the wait itself must see. Nothing outside a test sets
	// it: a test sets it to drop the connection at exactly that moment.
	beforeWait func()
	// detachMu guards the detach state: detachInitiated is made once a Detach begins the drain
	// of the inbox subscription and closed once Drain returns, with detachReconnects the
	// connection's reconnect count and detachBegan the time (with its monotonic reading), both
	// read just before it; detachConfirmed once the server has answered a flush sent after the
	// drain's UNSUB and a Detach read that answer before detachBegan plus sessionPullFlushBound;
	// and detachDone once the first Detach to reach the drain's terminal outcome records it,
	// detachErr, which no later one replaces. A caller whose own context ended leaves no terminal
	// outcome, so the next caller resumes where it stopped. It is separate from mu, so receive
	// holding mu never blocks a Detach reading this state, and no Detach holds it across the
	// drain, the flush, an observer or the wait for the drain.
	detachMu         sync.Mutex
	detachInitiated  chan struct{}
	detachConfirmed  bool
	detachDone       bool
	detachReconnects uint64
	detachBegan      time.Time
	detachErr        error

	// mu guards queue, heard, heardServer, serverHeard, droppedLoggedAt and droppedHeld.
	mu sync.Mutex
	// queue holds what the server sent on the inbox, heartbeats aside, until Next reads it.
	queue []*nats.Msg
	// heard is when the server last sent anything on the inbox, or the pull last sent a request,
	// on clock.
	heard time.Time
	// heardServer is when the server last sent anything on the inbox, on clock, the pull's own
	// requests aside, and serverHeard whether it has sent anything there yet (HeardServer). A
	// clock may read any moment, the zero time among them, so heardServer's value cannot tell.
	heardServer time.Time
	serverHeard bool
	// droppedLoggedAt is when receive last wrote its line for a message it dropped, on clock, and
	// droppedHeld how many it has dropped since without one (sessionPullDroppedLogEvery).
	droppedLoggedAt time.Time
	droppedHeld     int

	// flushEnded is the SessionConsumers' flush observer when the pull started (SetFlushObserver),
	// and drainBegun its drain observer (SetDrainObserver); both nil outside tests.
	flushEnded func(SessionPullFlushEnd)
	drainBegun func()

	// drain, when not nil, wraps the real sub.Drain so a test can hold its initiation.
	drain func() error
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
	// The connection is read through a watch (watchConnection), whose channel and life are taken
	// before the connection's reconnect count is read, so the watch misses no drop and no event
	// after that take. A drop or an event after the reads ends the pull rather than leaving it
	// waiting on a request the server dropped. A reconnect or a replacement between the take and
	// the reads ends nothing: the reads already found the connection and count it left, and the
	// request goes out on that connection (connWatch.lost). A close before the subscribe or the
	// pull's request fails Pull itself. A drop or an event after the reads and before the request,
	// which nats.go then refuses or sends on the new connection, ends the pull too: the cost is one
	// restart at the ack floor, where the cost of missing the event is a stalled relay.
	watch := s.client.watchConnection()
	conn := watch.conn
	s.pendingMu.Lock()
	flushEnded, drainBegun := s.flushEnded, s.drainBegun
	s.pendingMu.Unlock()
	p := &SessionPull{
		watch: watch, sessionID: sessionID, name: name, next: consumerAPI("MSG.NEXT", name), inbox: conn.NewInbox(),
		ack: "$JS.ACK." + Stream + "." + name + ".", request: request, logger: s.logger, heartbeat: s.pullHeartbeat,
		clock: cmp.Or(s.pullClock, clock.Real()), wake: make(chan struct{}, 1), flushEnded: flushEnded, drainBegun: drainBegun,
		created: s.repairs.createdOf(name),
	}
	if p.sub, err = conn.Subscribe(p.inbox, p.receive); err != nil {
		return nil, err
	}
	if err := p.pull(); err != nil {
		p.Stop()
		return nil, err
	}
	return p, nil
}

// receive takes what the server sends on the pull's inbox: a heartbeat only marks it heard, and
// anything else is queued for Next, except a message whose reply is not the consumer's own
// acknowledgement subject ($JS.ACK.<stream>.<consumer>.…, the form nats-server writes unless its
// js_ack_fc_v2 feature flag is set, and the one the listener's grant acknowledges on). The
// consumer delivered no such message; another connection published it into the inbox, as any
// grant that publishes every _INBOX. subject may. It is dropped (drop), so neither Next nor
// Release acts on it: Next could read no delivery from its reply and would end the pull, and an
// answer on a reply naming another consumer would answer that consumer's message. nats-server
// refuses a client's publish whose reply begins $JS.ACK., so such a message reaches the inbox
// today with some other reply; the check does not rely on that.
//
// A status is not checked: a message with no reply is the server's status as far as receive can
// tell, since a forged one carries the same subject and no reply. So a message another connection
// publishes into the inbox with no reply and a Status header of 409 or 503 is still queued, and
// Next ends the pull on it (the relay then restarts at the ack floor; nothing is acknowledged).
// A session's own grant closes it: natsgrant.Session publishes bus.SessionReplies
// (_INBOX.*.<session id>.>) in place of every _INBOX. subject, so a session publishes to no
// pull's inbox, _INBOX.<id>. A holder of the shared session user or of a host user still can.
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

// drop counts a message receive will not queue and writes its WARN line: the first, then at most
// one every sessionPullDroppedLogEvery on the pull's clock, each saying how many it held back since
// the line before, since whoever publishes into the inbox can do so as fast as it likes. A dropped
// message is not the server's, so it does not mark the pull heard.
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

// The status codes the server answers a pull request with, beside the messages it delivers.
const (
	pullStatusHeartbeat    = "100"
	pullStatusExpired      = "408"
	pullStatusConflict     = "409"
	pullStatusNoResponders = "503"
	// pullLeadershipChange is the description of the 409 that ends a waiting pull request when the
	// consumer's leader changes; the consumer still exists. pullConsumerDeleted is the description
	// of the 409 that ends each waiting pull request of a consumer being deleted.
	pullLeadershipChange = "Leadership Change"
	pullConsumerDeleted  = "Consumer Deleted"
)

// pullStatus is the status code and description of msg, a status the server sent on a pull's
// inbox, or "" for a message the consumer delivered, which carries its ack subject as its reply
// subject (and may carry any header of its own).
func pullStatus(msg *nats.Msg) (status, description string) {
	if msg.Reply != "" {
		return "", ""
	}
	return msg.Header.Get("Status"), msg.Header.Get("Description")
}

// pull sends a pull request for sessionPullBatch messages. It waits for no connection: a request
// nats.go refuses while it reconnects the connection fails at once as ErrReconnecting
// (Reconnecting), and its caller restarts the pull. One nats.go refuses for the close of the pull's
// connection is that connection's loss (lostIfClosed).
func (p *SessionPull) pull() error {
	p.mu.Lock()
	p.heard = p.clock.Now()
	p.mu.Unlock()
	if err := p.watch.conn.PublishRequest(p.next, p.inbox, p.request); err != nil {
		return p.lostIfClosed(Reconnecting(err))
	}
	p.remaining = sessionPullBatch
	return nil
}

// Next returns the next message the pull holds, waiting for one until ctx ends. It returns
// ErrSessionConsumerNotFound once the stream holds no such consumer, ErrSessionConsumerDeleted once
// the server ends the pull's request because the consumer was deleted, ErrSessionPullReconnected
// once the connection the pull request was sent on is lost, and ErrSessionPullStalled once the
// server has sent nothing for twice sessionPullHeartbeat.
func (p *SessionPull) Next(ctx context.Context) (SessionMessage, error) {
	for {
		if p.remaining == 0 {
			if err := p.pull(); err != nil {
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
			return sessionMessageOf(msg, p)
		case status == pullStatusExpired, status == pullStatusConflict && description == pullLeadershipChange:
			// The request ended; the next round sends another.
			p.remaining = 0
		case status == pullStatusNoResponders:
			return SessionMessage{}, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, p.name)
		case status == pullStatusConflict && description == pullConsumerDeleted:
			return SessionMessage{}, &SessionConsumerDeletedError{Consumer: p.name, Created: p.created}
		default:
			return SessionMessage{}, fmt.Errorf("bus: pull of session consumer %s: %s %s", p.name, status, description)
		}
	}
}

// take returns the first message the server sent that Next has not read, waiting until one comes,
// ctx ends, the pull's request is lost with its connection (connWatch), or the server has sent
// nothing for twice sessionPullHeartbeat on the pull's clock. The messages the server already sent
// are handed out first: they are the consumer's, not the lost request's, and acking one is a
// publish like any other. Each pass reads the watch (connWatch.lost) and then waits on the life it
// read and the next event channel too, so a loss that lands after the read wakes the wait, whose
// next pass answers it.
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

// lostErr is what a pull whose connection was lost ends with (take): ErrSessionPullReconnected,
// and on a running client that client's loss of its connection too (connectionLost), which names
// the client whose reconnect the caller waits for (Reconnected).
func (p *SessionPull) lostErr() error {
	if c := p.watch.client; c != nil && !c.stopped() {
		return fmt.Errorf("%w: %w", ErrSessionPullReconnected, &connectionLost{client: c})
	}
	return ErrSessionPullReconnected
}

// sessionMessageOf is the message the server delivered to pull as msg, whose reply subject carries
// its delivery (the JetStream ack subject).
func sessionMessageOf(msg *nats.Msg, pull *SessionPull) (SessionMessage, error) {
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
		SessionAcker: sessionAck{msg: msg, pull: pull},
	}, nil
}

// sessionAck answers a message pull delivered on the connection it arrived on, the pull's, by
// publishing to its reply subject; Ack and NakWithDelay are sent once. An answer waits for no
// connection: one nats.go refuses while it reconnects the connection fails at once as
// ErrReconnecting (Reconnecting), and the server delivers the message again once its ack wait has
// passed. One nats.go refuses for the close of that connection is the pull's lostIfClosed's.
type sessionAck struct {
	msg  *nats.Msg
	pull *SessionPull
}

func (a sessionAck) Ack() error        { return a.pull.lostIfClosed(Reconnecting(a.msg.Ack())) }
func (a sessionAck) InProgress() error { return a.pull.lostIfClosed(Reconnecting(a.msg.InProgress())) }
func (a sessionAck) NakWithDelay(delay time.Duration) error {
	return a.pull.lostIfClosed(Reconnecting(a.msg.NakWithDelay(delay)))
}

// lostIfClosed is err, nats.go's answer for a call made on the pull's connection: while that
// connection is still its running client's, nats.go's answer for its close is the loss, unsent,
// since nats.go refuses such a call before it writes anything (Conn.publish, Conn.unsubscribe),
// as the client's lostIfClosed names it, so its caller waits for the connection (Reconnected).
// Once the client has replaced the connection it is err as it is: a message answered there
// answers nats.ErrConnectionClosed, which no retry answers, since a retry would answer on the same
// closed connection.
func (p *SessionPull) lostIfClosed(err error) error {
	if c := p.watch.client; c != nil && closeAnswer(err) && c.Connection() == p.watch.conn {
		return c.lostIfClosed(err, p.watch.conn, true)
	}
	return err
}

// Stop ends the pull and leaves the messages it held and Next had not returned where they are:
// the server delivers each of them again once its ack wait (SessionConsumerAckWait) has passed.
// A caller that wants them back at once ends the pull with Release instead.
//
// On a live connection it waits, at most sessionPullStopFlush, for the server to confirm the
// unsubscribe (a flush), so the pull's inbox has no subscription left on this connection by the
// time Stop returns. nats-server drops a waiting pull request once no subscription on its reply
// subject is left (nats-server v2.15.1 server/consumer.go, nextWaiting and processWaiting), so the
// caller's restart reads no request of this pull's as waiting and pulls again. Without the wait,
// the server could take a message stored after Stop for the old request while the unsubscribe was
// still on its way, and that message would wait out the consumer's ack wait. The unsubscribe takes
// away this connection's subscription only: after a reconnect in place, an earlier connection's
// stays at the server until it reads that connection's close, and a request of this pull can take
// a message until then, which is why a pull that reports its connection event
// (ConnectionEvent) is not stopped but kept for its hand-over or for a restart that fences the
// consumer first (SessionConsumers.Fence). On a connection that is down the unsubscribe only
// drops the subscription from the client, which then sends it to no server.
func (p *SessionPull) Stop() {
	_ = p.sub.Unsubscribe()
	if p.watch.conn.IsConnected() {
		_ = p.watch.conn.FlushTimeout(sessionPullStopFlush)
	}
}

// sessionPullStopFlush bounds Stop's wait for the server to confirm a pull's unsubscribe.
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

// ConnectionEvent reports whether the connection the pull's requests go out on had an event since
// the pull sent its first request: nats.go reported it dropped, it reconnected in place, or the
// client closed it or replaced it with another it dialled. A pull that reports one may have left a
// request standing at the server that no detach on the client can take away, the old
// connection's subscription on the pull's inbox holding it until the server reads that
// connection's close (ErrSessionPullReconnected), so its caller keeps it as the run's lost pull
// whatever ended its relay's loop, and the step after it fences the consumer
// (SessionConsumers.Fence) and gives back by a RESET what it held (ResetHandedOver). A read of the
// connection's reconnect count that cannot take nats.go's connection lock within ConnLockWait is
// read as an event, so a held reconnect handshake cannot hold the caller.
func (p *SessionPull) ConnectionEvent() bool {
	w := p.watch
	if !lifeCurrent(w.life) || (w.client != nil && w.client.Connection() != w.conn) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), ConnLockWait)
	defer cancel()
	reconnects, answered := readWithin(ctx, func() uint64 { return w.conn.Stats().Reconnects })
	return !answered || reconnects != w.reconnects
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
// this pull can still take a message, which the fence after it holds off (ConnectionEvent,
// SessionConsumers.Fence). A caller
// that holds messages of this pull's consumer elsewhere -- a relay holding frames it published --
// detaches first, so that naking those does not deliver them straight back into the pull it is
// giving up, from where they reach the next owner only once Release naks them again, as a further
// delivery and out of stream order; and so that the fence after it reads no request of this pull's
// that only the new connection's subscription reaches as waiting. Release and Leave detach by
// themselves, so a caller that only returns what the pull holds needs this not at all.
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
		// Read before the drain is called, so no later than nats.go starts the timer of the flush
		// its drain opens with (checkDrained).
		p.detachBegan = time.Now()
	}
	initiated := p.detachInitiated
	p.detachMu.Unlock()
	if begins {
		// The inbox is drained, not unsubscribed: an unsubscribe drops what nats.go holds unread,
		// which is what Release returns. A drain hands those messages to receive, which queues them.
		var err error
		if p.drain != nil {
			err = p.drain()
		} else {
			err = p.sub.Drain()
		}
		if err != nil {
			// Drain fails only on a closed connection (nats.go v1.55.0: ErrConnectionClosed; its
			// other error, a subscription with no connection, cannot arise here), which is the
			// connection's loss while it is still the running client's (lostIfClosed). The close has
			// already ended the subscription and thrown away what nats.go held unread, so those
			// messages reach neither Release nor the server and are delivered again only once their
			// ack wait has passed. The wait below would end at once on the invalid subscription and
			// report nothing, so the failure is the drain's outcome instead. Stop is kept as a guard
			// for any other drain failure; on a closed connection it does nothing.
			p.Stop()
			err = p.detachEnded(fmt.Errorf("bus: the inbox subscription of the pull of consumer %q could not be drained, so the messages nats.go held unread are lost: %w", p.name, p.lostIfClosed(err)))
			close(initiated)
			return err
		}
		// On a connected link, Drain queues UNSUB before returning (nats.go v1.55.0).
		// A reuser may flush only after this signal, so its PONG confirms that UNSUB.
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
	// The server reads a connection in order, so its answer to a PING sent after the drain's
	// UNSUB confirms it took the UNSUB. nats.go's initial drain flush also asks, but checkDrained
	// ignores its error and then waits for pending callbacks. Detach asks until the server answers once.
	//
	// Before bound, a subscription already removed by checkDrained followed its own
	// answered flush and delivery of all queued MSGs, or a close/reconnect rejected below.
	// Otherwise our PONG precedes any timeout removal: nats.go starts its flush no earlier
	// than began, and readLoop queues all preceding MSGs before reading that PONG.
	// With no close/reconnect, UNSUB prevents further deliveries in either safe case.
	// From bound on neither case is established: nats.go may have removed the subscription
	// after an unanswered flush and dropped later MSGs. Detach sends no flush then and
	// counts no late answer as confirmation.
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
	// The wait sets no deadline of its own. After its initial flush, nats.go's checkDrained waits
	// for receive to finish all pending callbacks, or for the subscription or connection to close.
	// That pending-callback loop has no deadline. A deadline of Detach's own would also end the wait
	// on a link that is live but slow. Release would then read the queue while nats.go still held
	// messages: the drain would queue them after that read, nobody would return them, and the next
	// owner would have them only once SessionConsumerAckWait had passed. Only a caller that must
	// not wait gives a deadline, through ctx.
	tick := time.NewTicker(sessionPullDrainPoll)
	defer tick.Stop()
	for p.sub.IsValid() && ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	// A caller that stopped waiting before the server confirmed the UNSUB, or before nats.go
	// ended the drain, leaves the drain's outcome to the next call.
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
		// nats.go writes no UNSUB while it reconnects, and sends the draining subscription again
		// once it has, so the server keeps the inbox's interest.
		return p.detachEnded(fmt.Errorf("bus: the connection of the pull of consumer %q reconnected while its inbox subscription drained, so the server may still deliver into it what is then not returned", p.name))
	case p.watch.conn.IsClosed():
		// A close invalidates the subscription even when nats.go still holds unread messages;
		// the confirmed UNSUB alone does not prove those reached receive.
		return p.detachEnded(fmt.Errorf("bus: the connection of the pull of consumer %q closed before its inbox subscription's drain could be confirmed complete, so messages nats.go held unread may not be returned: %w", p.name, nats.ErrConnectionClosed))
	}
	return p.detachEnded(nil)
}

// detachEnded records err as the drain's outcome unless a Detach has recorded one already, and
// returns the outcome recorded. The first outcome is the pull's: a concurrent Detach that reaches
// the end later, when the connection may have closed since the drain ended, answers it as every
// later Detach does.
func (p *SessionPull) detachEnded(err error) error {
	p.detachMu.Lock()
	if !p.detachDone {
		p.detachDone, p.detachErr = true, err
	}
	err = p.detachErr
	p.detachMu.Unlock()
	return err
}

// flushWithin is the server's answer to a PING sent now: nil once it answered, else why it did
// not before ctx ended or bound passed, bound being the drain's start plus nats.go's own bound on
// a flush (sessionPullFlushBound). It tells the pull's flush observer, if any, how the flush
// ended.
func (p *SessionPull) flushWithin(ctx context.Context, bound time.Time) error {
	bounded, cancel := context.WithDeadline(ctx, bound)
	defer cancel()
	err := p.watch.conn.FlushWithContext(bounded)
	if p.flushEnded != nil {
		p.flushEnded(flushEndOf(ctx, err))
	}
	return err
}

// flushEndOf is how a flush that ended with err ended, caller being Detach's caller's context:
// FlushWithContext answers the context's own error once that context ends.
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
	returned, nakErr := ReturnMessages(fmt.Sprintf("the pull of consumer %q", p.name), p.takeHeld())
	return returned, errors.Join(detachErr, nakErr)
}

// Leave ends the pull as Release does, detaching it (Detach, under ctx), and drops every message
// it holds that Next did not read without naking any, reporting how many it dropped and the
// detach's error. A caller that gives them back by a RESET of the consumer
// (SessionConsumers.ResetHandedOver) leaves them to it: the RESET sends again every message the
// consumer delivered and was not acked for, these among them.
func (p *SessionPull) Leave(ctx context.Context) (int, error) {
	detachErr := p.Detach(ctx)
	return len(p.takeHeld()), detachErr
}

// takeHeld takes every message the pull holds that Next did not read, leaving it none: each the
// consumer delivered. A pull request's status (408, 409, 503) carries no ack subject, so there is
// nothing to return to the server for it.
func (p *SessionPull) takeHeld() []SessionAcker {
	p.mu.Lock()
	queue := p.queue
	p.queue = nil
	p.mu.Unlock()
	held := make([]SessionAcker, 0, len(queue))
	for _, msg := range queue {
		if status, _ := pullStatus(msg); status == "" {
			held = append(held, sessionAck{msg: msg, pull: p})
		}
	}
	return held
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
