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

type SessionAcker interface {
	Ack() error
	InProgress() error
	NakWithDelay(delay time.Duration) error
}

type SessionMessage struct {
	Subject   string
	Header    nats.Header
	Data      []byte
	StreamSeq uint64
	Delivered uint64
	StoredAt  time.Time
	SessionAcker
}

const (
	sessionPullBatch           = SessionConsumerMaxAckPending
	sessionPullExpires         = 30 * time.Second
	sessionPullHeartbeat       = 15 * time.Second
	SessionPullDrainWait       = time.Second
	sessionPullFlushBound      = 10 * time.Second
	sessionPullDrainPoll       = 10 * time.Millisecond
	sessionPullDroppedLogEvery = time.Minute
)

var ErrSessionPullStalled = errors.New("bus: the session consumer's pull heard nothing from the server")

var ErrSessionPullReconnected = errors.New("bus: the session consumer's pull request was lost with its connection")

// ErrSessionConsumerDeleted is matched by the error of a pull whose request the server ended with
// its consumer-deleted answer (409 Consumer Deleted): something deleted the consumer under the
// pull. The error names the consumer and the server's answer, its status and description as the
// reply carried them.
var ErrSessionConsumerDeleted = errors.New("bus: the session consumer was deleted under its pull")

var errSessionPullLateConfirmation = errors.New("the inbox drain was not confirmed before nats.go's initial flush bound")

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
	BeforeRequest(ctx context.Context, request PullRequest)
	RequestSent(request PullRequest, err error)
}

type SessionPullFlushEnd int

const (
	SessionPullFlushAnswered SessionPullFlushEnd = iota + 1
	SessionPullFlushEndedByCaller
	SessionPullFlushEndedOtherwise
)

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
	pullConsumerDeleted    = "Consumer Deleted"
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
		return p.lostIfClosed(err)
	}
	p.remaining = sessionPullBatch
	return nil
}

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
			return sessionMessageOf(msg, p)
		case status == pullStatusExpired, status == pullStatusConflict && description == pullLeadershipChange:
			p.remaining = 0
		case status == pullStatusNoResponders:
			return SessionMessage{}, fmt.Errorf("%w: %s", ErrSessionConsumerNotFound, p.name)
		case status == pullStatusConflict && description == pullConsumerDeleted:
			return SessionMessage{}, fmt.Errorf("%w: %s (%s %s)", ErrSessionConsumerDeleted, p.name, status, description)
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

func (p *SessionPull) Stop() {
	_ = p.sub.Unsubscribe()
	if p.watch.conn.IsConnected() {
		_ = p.watch.conn.FlushTimeout(sessionPullStopFlush)
	}
}

const sessionPullStopFlush = 2 * time.Second

func (p *SessionPull) HeardServer() (time.Duration, bool) {
	p.mu.Lock()
	heard, ok := p.heardServer, p.serverHeard
	p.mu.Unlock()
	if !ok {
		return 0, false
	}
	return p.clock.Now().Sub(heard), true
}

func (p *SessionPull) Connected() bool { return p.watch.conn.IsConnected() }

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
			err = p.detachEnded(fmt.Errorf("bus: the inbox subscription of the pull of consumer %q could not be drained, so the messages nats.go held unread are lost: %w", p.name, p.lostIfClosed(err)))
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
