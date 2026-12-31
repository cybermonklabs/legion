package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
)

type SessionAcker interface {
	Ack() error
	InProgress() error
	NakWithDelay(delay time.Duration) error
}

type SessionMessage struct {
	Subject     string
	Header      nats.Header
	Data        []byte
	StreamSeq   uint64
	ConsumerSeq uint64
	Delivered   uint64
	StoredAt    time.Time
	SessionAcker
}

const (
	sessionPullBatch      = SessionConsumerMaxAckPending
	sessionPullExpires    = 30 * time.Second
	sessionPullHeartbeat  = 15 * time.Second
	SessionPullDrainWait  = time.Second
	sessionPullFlushBound = 10 * time.Second
	sessionPullDrainPoll  = 10 * time.Millisecond
	sessionAckSyncWait    = 2 * time.Second

	sessionPullUntakenWait     = 50 * time.Millisecond
	sessionPullUntakenWaitMax  = time.Second
	sessionPullUntakenReadWait = time.Second
)

var ErrSessionPullStalled = errors.New("bus: the session consumer's pull heard nothing from the server")

var ErrSessionPullReconnected = errors.New("bus: the session consumer's pull request was lost with its connection")

// ConsumerBound is how long the caller may still act on a session's consumer: how long a pull
// (SessionConsumers.Pull) may still take messages, a frame may still be sent
// (SessionConsumers.Publish), and a hand-back may still nak what it gives back (ReturnMessages,
// SessionPull.Release). A pull reads it before each pull request it sends, while Next waits, as
// Next hands out each message, and as each message arrives. It shortens no request: each waits
// sessionPullExpires at the server.
//
// Once the bound is zero or less, the pull sends no request, and Next hands out nothing and
// returns ErrSessionConsumerBound, a Next that is waiting when the bound runs out included: what the
// pull holds stays in it for Release. A message that arrives once the bound is zero or less is
// left unanswered, with no ack, no nak and no progress. Next never returns it and Release never
// naks it, so the server delivers it again once the consumer's ack wait (SessionConsumerAckWait)
// has passed, or sooner at a restart of the consumer at its ack floor (RestartAtFloor).
//
// A request already waiting at the server goes on waiting until it expires. A caller that wants
// the server to hand that request nothing more detaches the pull (Detach): the server drops a
// waiting request whose inbox has no subscriber, at the next message it would deliver to it or
// the next time it reads its waiting requests, without handing it that message (nats-server
// v2.15.1 server/consumer.go:4519-4559, nextWaiting, and :5143-5157, processWaiting). That holds
// on a server with neither leaf nodes nor gateways enabled: with either on, the server goes on
// handing messages to a request it took less than 2 s before, since a leaf node or a gateway may
// still carry its interest (defaultGatewayRecentSubExpiration, consumer.go:4522 and :5145-5149). A
// nil bound bounds nothing.
type ConsumerBound func() time.Duration

// ErrSessionConsumerBound ends a pull's Next once the pull's bound (ConsumerBound) has run out:
// Next hands out no message and sends no pull request past it, and what the pull holds stays in
// it for Release. SessionConsumers.Publish returns it too, and sends nothing, for a frame whose
// bound has run out by the time the frame could be sent, and so do ReturnMessages and
// SessionPull.Release for the messages a bound that ran out left unanswered. It promises nothing
// of a later Next on the same pull, the bound above zero again included: a message that arrived
// past the bound was left unanswered (receive) without counting against the request in flight, so
// such a Next can wait for that request to expire, or for the pull to stall, before it pulls
// again. A caller that pulls again starts a new pull (SessionConsumers.Pull).
var ErrSessionConsumerBound = errors.New("bus: the act on the session consumer is past its bound")

var errSessionPullLateConfirmation = errors.New("the inbox drain was not confirmed before nats.go's initial flush bound")

type SessionPull struct {
	watch                        connWatch
	sub                          *nats.Subscription
	sessionID, name, next, inbox string
	own                          *natsconn.OwnDeliveries
	request                      sessionPullRequest
	bound                        ConsumerBound
	logger                       *slog.Logger
	remaining                    int
	heartbeat                    time.Duration
	stall                        time.Duration
	clock                        clock.Clock
	wake                         chan struct{}
	beforeWait                   func()
	detachMu                     sync.Mutex
	detachInitiated              chan struct{}
	detachConfirmed              bool
	detachDone                   bool
	detachReconnects             uint64
	detachBegan                  time.Time
	detachErr                    error

	mu          sync.Mutex
	queue       []*nats.Msg
	heard       time.Time
	heardServer time.Time
	serverHeard bool
	waiting     int
	answered    bool
	looked      SessionLook

	flushEnded     func(SessionPullFlushEnd)
	drainBegun     func()
	beforeNextPull func(sessionID string)

	drain func() error

	observer PullObserver
	origin   PullOrigin
	requests uint64

	stands       func(context.Context) error
	untakenSince time.Time
	untakenAgain time.Time
	untakenWait  time.Duration
	untakenRead  error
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

type sessionPullRequest struct {
	Batch     int           `json:"batch"`
	Expires   time.Duration `json:"expires"`
	Heartbeat time.Duration `json:"idle_heartbeat"`
}

// PullOption changes how a pull starts (SessionConsumers.Pull).
type PullOption func(*SessionPull)

// PullRequeued has the pull's first request ask for exactly n messages: those that the restart
// before it had the server put back (SessionConsumerStart.Requeued). The server delivers those
// without a search of the stream, and a request for more would start one behind them.
func PullRequeued(n int) PullOption {
	return func(p *SessionPull) { p.request.Batch = max(n, 1) }
}

// Pull starts a pull of sessionID's consumer name. Its first request asks for one message, or for
// what PullRequeued names, so a session that answers nothing normally costs the server no search past
// its first unread message. Once the session answered a frame of the pull (FrameSent, FrameAnswered),
// each request asks for sessionPullBatch messages. Until then the pull sends no request while a
// frame waits for its answer, asks for twice as many after a request that was filled, and for as
// many again after one that ran out.
//
// bound, nil for none, is how long the pull may still take messages (ConsumerBound): Pull returns
// ErrSessionConsumerBound, and starts nothing, once it has run out. A pull started while the
// connection is down sends nothing and answers the loss at once, unsent, as every request of the
// session consumers' client does (withLossAtOnce, connForRequest). A pull whose ctx has already
// ended sends nothing either and answers ctx's error: its caller has given it up, and a request sent
// then would take messages into a pull nobody reads, each awaiting an ack until a release or a
// restart gives it back.
func (s *SessionConsumers) Pull(ctx context.Context, sessionID, name string, bound ConsumerBound, options ...PullOption) (*SessionPull, error) {
	if !consumerNameToken(name) {
		return nil, fmt.Errorf("%w: consumer %q", ErrNoSessionConsumerName, name)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("bus: the pull of consumer %q sent no pull request, since its caller's context had ended (%v): %w", name, context.Cause(ctx), err)
	}
	if err := s.client.connForRequest(ctx); err != nil {
		return nil, err
	}
	watch, err := s.client.watchConnectionWithin(ctx)
	if err != nil {
		return nil, err
	}
	conn := watch.conn
	s.pendingMu.Lock()
	flushEnded, drainBegun, observer, beforeNextPull := s.flushEnded, s.drainBegun, s.pullObserver, s.beforeNextPull
	s.pendingMu.Unlock()
	p := &SessionPull{
		watch: watch, sessionID: sessionID, name: name, next: consumerAPI("MSG.NEXT", name), inbox: conn.NewInbox(),
		request: sessionPullRequest{Batch: 1, Expires: s.pullExpires, Heartbeat: s.pullHeartbeat},
		bound:   bound, logger: s.logger, heartbeat: s.pullHeartbeat, stall: cmp.Or(s.pullStall, 2*s.pullHeartbeat),
		clock: cmp.Or(s.pullClock, clock.Real()), wake: make(chan struct{}, 1), flushEnded: flushEnded, drainBegun: drainBegun, beforeNextPull: beforeNextPull,
		observer: observer,
		stands: func(ctx context.Context) error {
			_, err := s.standing(ctx, name)
			return err
		},
	}
	for _, option := range options {
		option(p)
	}
	if observer != nil {
		p.origin, _ = PullOriginOf(ctx)
	}
	p.own = natsconn.NewOwnDeliveries(Stream, name, s.logger.With(slog.String("session_id", sessionID)), p.clock)
	inbox, subscribed, err := subscribedWithin(ctx, func() (*nats.Subscription, error) { return conn.Subscribe(p.inbox, p.receive) })
	if !subscribed {
		return nil, s.client.unreadBeforeSend(ctx, conn)
	}
	if err != nil {
		return nil, err
	}
	p.sub = inbox
	if err := p.pull(ctx); err != nil {
		p.Stop()
		return nil, err
	}
	return p, nil
}

func (p *SessionPull) receive(msg *nats.Msg) {
	status, _ := pullStatus(msg)
	if status == "" {
		if _, own := p.own.Of(msg); !own {
			return
		}
	}
	late := status == "" && p.pastBound()
	p.mu.Lock()
	p.heard = p.clock.Now()
	p.heardServer, p.serverHeard = p.heard, true
	if status != pullStatusHeartbeat {
		if !late {
			p.queue = append(p.queue, msg)
		}
	} else if look, told := sessionLookOf(msg.Header); told {
		p.looked = look
	}
	p.mu.Unlock()
	if late {
		return
	}
	p.wakeNext()
}

func (p *SessionPull) wakeNext() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *SessionPull) pastBound() bool {
	return p.bound != nil && p.bound() <= 0
}

func (p *SessionPull) boundTimer() (ends <-chan time.Time, stop func(), past bool) {
	if p.bound == nil {
		return nil, func() {}, false
	}
	left := p.bound()
	if left <= 0 {
		return nil, func() {}, true
	}
	timer := clock.Real().NewTimer(left)
	return timer.C(), func() { timer.Stop() }, false
}

// FrameSent tells the pull that the session is sent a frame of a message the pull handed on. Until
// the session has answered a frame of the pull, the pull sends no request while a frame waits for its
// answer (FrameAnswered), and it sets no limit to that wait other than the pull's bound
// (ConsumerBound): a relay ends the pull at its receipt deadline.
func (p *SessionPull) FrameSent() {
	p.mu.Lock()
	p.waiting++
	p.mu.Unlock()
}

// FrameAnswered tells the pull of the first answer to a frame that FrameSent told it of. An answer
// the listener gave for the session, withheld, ends the frame's wait and is no answer of the session.
func (p *SessionPull) FrameAnswered(withheld bool) {
	p.mu.Lock()
	p.waiting--
	p.answered = p.answered || !withheld
	p.mu.Unlock()
	p.wakeNext()
}

func (p *SessionPull) holdsRequest() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.answered && p.waiting > 0
}

func (p *SessionPull) awaitAnswer(ctx context.Context) error {
	for p.holdsRequest() {
		boundEnds, stopBound, past := p.boundTimer()
		if past {
			return ErrSessionConsumerBound
		}
		if p.watch.lost() {
			stopBound()
			return p.lostErr()
		}
		if p.beforeWait != nil {
			p.beforeWait()
		}
		select {
		case <-p.wake:
		case <-p.watch.life:
		case <-p.watch.changed:
		case <-boundEnds:
		case <-ctx.Done():
			stopBound()
			return ctx.Err()
		}
		stopBound()
	}
	return nil
}

// Looked is what the pull's last idle heartbeat said, and zero before the first one.
func (p *SessionPull) Looked() SessionLook {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.looked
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
	if err := p.mayRequest(ctx); err != nil {
		return err
	}
	if p.pastBound() {
		return ErrSessionConsumerBound
	}
	p.requests++
	p.mu.Lock()
	p.heard = p.clock.Now()
	if p.answered {
		p.request.Batch = sessionPullBatch
	}
	p.mu.Unlock()
	body, err := json.Marshal(p.request)
	if err == nil {
		err = Reconnecting(p.watch.conn.PublishRequest(p.next, p.inbox, body))
	}
	if p.observer != nil {
		p.observer.RequestSent(request, err)
	}
	if err != nil {
		return err
	}
	p.remaining = p.request.Batch
	return nil
}

func (p *SessionPull) mayRequest(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.untakenStalled(); err != nil {
		return err
	}
	if p.requests > 0 && p.watch.conn.IsConnected() && p.watch.lostRequest() {
		return p.lostErr()
	}
	return nil
}

// Next hands over the consumer's next message, and sends the pull's next request once the one
// before it was delivered in full or ended: it ended where the server answers that it expired or
// that the consumer's leader changed (a 408, or a 409 Leadership Change), and where no server took
// it (a 503). A server can answer 503 for a consumer it does not hold, and also for one it holds
// while the consumer's leader changes: a new leader can answer reads of the consumer before it
// takes pull requests, and the other servers hear that it takes them only over their routes. So at
// a 503 the pull reads the consumer, for at most a second, and ends with ErrSessionConsumerNotFound
// only where the read finds no consumer. Where the read finds it, or fails, as it can while the
// consumer has no leader, the pull sends its next request after a wait that doubles from 50 ms up
// to a second. Once its requests have gone untaken for two heartbeat intervals since the first
// 503, it ends with ErrSessionPullStalled: a wait ends at that bound at the latest, and the pull
// sends no request past it, also where an observer's BeforeRequest holds the request past it. The
// pull keeps the wait and the bound past a call that its context ends: its next call waits out the
// rest of the wait, or ends stalled, before it sends a request. A loss of the pull's connection
// during the read or the wait ends it with ErrSessionPullReconnected. So does a loss that the pull
// finds just before it sends its next request, after an observer's BeforeRequest, once the
// connection that replaced the lost one has connected, where the server would hold that request
// for a pull that has ended; the pull then does not send it. A reconnect that completes between
// that check and the send lets the request out on the new connection: the pull hands over any
// message already delivered for it, and then ends at the loss. While NATS still reconnects,
// nats.go refuses the request, and Next answers ErrReconnecting.
func (p *SessionPull) Next(ctx context.Context) (SessionMessage, error) {
	for {
		if p.pastBound() {
			return SessionMessage{}, ErrSessionConsumerBound
		}
		if p.remaining == 0 {
			if err := p.awaitAnswer(ctx); err != nil {
				return SessionMessage{}, err
			}
			if p.beforeNextPull != nil {
				p.beforeNextPull(p.sessionID)
			}
			if err := p.awaitUntaken(ctx); err != nil {
				return SessionMessage{}, err
			}
			if err := p.pull(ctx); err != nil {
				return SessionMessage{}, err
			}
		}
		msg, err := p.take(ctx)
		if err != nil {
			return SessionMessage{}, err
		}
		status, description := pullStatus(msg)
		if status != pullStatusNoResponders {
			p.untakenSince = time.Time{}
		}
		switch {
		case status == "":
			if p.pastBound() {
				p.mu.Lock()
				p.queue = slices.Insert(p.queue, 0, msg)
				p.mu.Unlock()
				return SessionMessage{}, ErrSessionConsumerBound
			}
			if p.remaining--; p.remaining == 0 {
				p.request.Batch = min(2*p.request.Batch, sessionPullBatch)
			}
			return sessionMessageOf(msg)
		case status == pullStatusExpired, status == pullStatusConflict && description == pullLeadershipChange:
			p.remaining = 0
		case status == pullStatusNoResponders:
			p.remaining = 0
			if err := p.untaken(ctx); err != nil {
				return SessionMessage{}, err
			}
		default:
			return SessionMessage{}, fmt.Errorf("bus: pull of session consumer %s: %s %s", p.name, status, description)
		}
	}
}

func (p *SessionPull) untaken(ctx context.Context) error {
	if p.untakenSince.IsZero() {
		p.untakenSince, p.untakenWait = p.clock.Now(), sessionPullUntakenWait
	}
	bound, endBound := p.watch.bound(ctx)
	asked, endAsk := p.clock.WithTimeout(bound, sessionPullUntakenReadWait)
	p.untakenRead = p.stands(asked)
	endAsk()
	endBound()
	if errors.Is(p.untakenRead, ErrSessionConsumerNotFound) {
		return p.untakenRead
	}
	p.untakenAgain = p.clock.Now().Add(p.untakenWait)
	if stalled := p.untakenSince.Add(2 * p.heartbeat); p.untakenAgain.After(stalled) {
		p.untakenAgain = stalled
	}
	p.untakenWait = min(2*p.untakenWait, sessionPullUntakenWaitMax)
	return nil
}

func (p *SessionPull) awaitUntaken(ctx context.Context) error {
	if p.untakenSince.IsZero() {
		return nil
	}
	timer := p.clock.NewTimerAt(p.untakenAgain)
	defer timer.Stop()
	for waited := false; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.watch.lost() {
			return p.lostErr()
		}
		if err := p.untakenStalled(); err != nil {
			return err
		}
		if waited || !p.clock.Now().Before(p.untakenAgain) {
			return nil
		}
		select {
		case <-timer.C():
			waited = true
		case <-p.watch.life:
		case <-p.watch.changed:
		case <-ctx.Done():
		}
	}
}

func (p *SessionPull) untakenStalled() error {
	if p.untakenSince.IsZero() {
		return nil
	}
	untaken := p.clock.Now().Sub(p.untakenSince)
	switch {
	case untaken < 2*p.heartbeat:
		return nil
	case p.untakenRead != nil:
		return fmt.Errorf("%w: no server took a pull request of session consumer %s for %s, and the last read of the consumer failed: %v", ErrSessionPullStalled, p.name, untaken, p.untakenRead)
	default:
		return fmt.Errorf("%w: no server took a pull request of session consumer %s for %s, while the server held the consumer", ErrSessionPullStalled, p.name, untaken)
	}
}

const (
	requeuedFirstWait = time.Second
	requeuedNextWait  = 100 * time.Millisecond
)

// AwaitRequeued waits for the messages that the restart start had the server put back, before the
// first Next: up to a second for the first of them, and then until all came or none came for a tenth
// of a second. A newer message ends the wait, since the server delivers what it put back first. The
// pull then hands on those that came in stream order, before any other. The server delivers them in
// the order they reached its queue, where a message that an ending relay returned stands before one
// that it could not return. A message that comes after the wait keeps the server's order.
// AwaitRequeued answers how many came, with an error where the pull or ctx ended first.
func (p *SessionPull) AwaitRequeued(ctx context.Context, start SessionConsumerStart) (int, error) {
	clk := clock.Real()
	came, until := 0, clk.Now().Add(requeuedFirstWait)
	for {
		timer := clk.NewTimer(until.Sub(clk.Now()))
		waiting := true
		var ended error
		select {
		case <-p.wake:
		case <-timer.C():
			waiting = false
		case <-p.watch.life:
			ended = p.lostErr()
		case <-p.watch.changed:
			ended = p.lostErr()
		case <-ctx.Done():
			ended = ctx.Err()
		}
		timer.Stop()
		p.mu.Lock()
		requeued, rest, newer := p.requeuedLocked(start.PriorDelivered)
		if ended != nil || !waiting || newer || len(requeued) >= start.Requeued {
			slices.SortFunc(requeued, func(a, b sequencedMsg) int { return cmp.Compare(a.seq, b.seq) })
			p.queue = p.queue[:0]
			for _, msg := range requeued {
				p.queue = append(p.queue, msg.msg)
			}
			p.queue = append(p.queue, rest...)
			p.mu.Unlock()
			return len(requeued), ended
		}
		p.mu.Unlock()
		if len(requeued) > came {
			came, until = len(requeued), clk.Now().Add(requeuedNextWait)
		}
	}
}

type sequencedMsg struct {
	seq uint64
	msg *nats.Msg
}

func (p *SessionPull) requeuedLocked(through uint64) (requeued []sequencedMsg, rest []*nats.Msg, newer bool) {
	for _, msg := range p.queue {
		if status, _ := pullStatus(msg); status != "" {
			rest = append(rest, msg)
			continue
		}
		if meta, err := msg.Metadata(); err == nil && meta.Sequence.Stream <= through {
			requeued = append(requeued, sequencedMsg{meta.Sequence.Stream, msg})
			continue
		}
		rest, newer = append(rest, msg), true
	}
	return requeued, rest, newer
}

// HoldsHandedOut reports whether the pull holds its next message already, and that one can have been handed out before.
func (p *SessionPull) HoldsHandedOut(start SessionConsumerStart) bool {
	_, handedOut := p.nextHandedOut(start)
	return handedOut
}

// AwaitHandedOut is HoldsHandedOut for a pull that holds no message: it waits a tenth of a second for the next one,
// where a request of the pull can still bring one.
func (p *SessionPull) AwaitHandedOut(ctx context.Context, start SessionConsumerStart) bool {
	if p.remaining == 0 {
		return p.HoldsHandedOut(start)
	}
	timer := clock.Real().NewTimer(requeuedNextWait)
	defer timer.Stop()
	for {
		if held, handedOut := p.nextHandedOut(start); held {
			return handedOut
		}
		select {
		case <-p.wake:
		case <-timer.C():
			return false
		case <-p.watch.life:
			return false
		case <-p.watch.changed:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (p *SessionPull) nextHandedOut(start SessionConsumerStart) (held, handedOut bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) == 0 {
		return false, false
	}
	if status, _ := pullStatus(p.queue[0]); status != "" {
		return true, false
	}
	msg, err := sessionMessageOf(p.queue[0])
	return true, err == nil && start.HandedOutBefore(msg)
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
		stalled := p.heard.Add(p.stall).Sub(p.clock.Now())
		p.mu.Unlock()
		boundEnds, stopBound, past := p.boundTimer()
		if past {
			return nil, ErrSessionConsumerBound
		}
		if p.watch.lost() {
			stopBound()
			return nil, p.lostErr()
		}
		if stalled <= 0 {
			stopBound()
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
		case <-boundEnds:
		case <-ctx.Done():
			timer.Stop()
			stopBound()
			return nil, ctx.Err()
		}
		timer.Stop()
		stopBound()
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
		ConsumerSeq:  meta.Sequence.Consumer,
		Delivered:    meta.NumDelivered,
		StoredAt:     meta.Timestamp,
		SessionAcker: sessionAck{msg},
	}, nil
}

type sessionAck struct{ msg *nats.Msg }

func (a sessionAck) Ack() error        { return Reconnecting(a.msg.Ack()) }
func (a sessionAck) InProgress() error { return Reconnecting(a.msg.InProgress()) }
func (a sessionAck) AckSync() error {
	return Reconnecting(a.msg.AckSync(nats.AckWait(sessionAckSyncWait)))
}
func (a sessionAck) NakWithDelay(delay time.Duration) error {
	return Reconnecting(a.msg.NakWithDelay(delay))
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

// MayLeaveRequest says of a pull that was detached whether the server can still hold its last
// request, which then takes the consumer's next message until it expires (SessionConsumers.PullExpires):
// the server did not confirm the end of the inbox subscription, or the connection that carried the
// request was lost, and the server can hold that connection open longer than the client. nats.go
// reports a loss beside the connection, so a detach on the connection that replaced it can end first
// (connWatch.lost): the count of reconnects says so at once.
func (p *SessionPull) MayLeaveRequest() bool {
	p.detachMu.Lock()
	confirmed := p.detachDone && p.detachErr == nil && p.detachReconnects == p.watch.reconnects
	p.detachMu.Unlock()
	return !confirmed || p.watch.lost()
}

func (p *SessionPull) WaitConnected(ctx context.Context) bool {
	return p.watch.client.ensureConnWithContext(ctx) == nil && p.Connected()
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
	}
	initiated := p.detachInitiated
	p.detachMu.Unlock()
	drained := false
	if begins {
		_, drained = readWithin(ctx, func() struct{} {
			p.beginDetach(initiated)
			return struct{}{}
		})
	} else {
		select {
		case <-initiated:
			drained = ctx.Err() == nil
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
	if !confirmed && drained {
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

func (p *SessionPull) beginDetach(initiated chan<- struct{}) {
	reconnects := p.watch.conn.Stats().Reconnects
	p.detachMu.Lock()
	p.detachReconnects, p.detachBegan = reconnects, time.Now()
	p.detachMu.Unlock()
	drain := p.sub.Drain
	if p.drain != nil {
		drain = p.drain
	}
	if err := drain(); err != nil {
		p.Stop()
		_ = p.detachEnded(fmt.Errorf("bus: the inbox subscription of the pull of consumer %q could not be drained, so the messages nats.go held unread are lost: %w", p.name, err))
		close(initiated)
		return
	}
	close(initiated)
	if p.drainBegun != nil {
		p.drainBegun()
	}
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
	err := flushUnder(bounded, p.watch.conn)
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
// not read, while bound holds (ReturnMessages; nil bounds nothing), and reports how many it
// returned. It detaches the pull (Detach, under ctx) before it naks any of them, so the server has
// no interest of this pull's on its connection left to deliver them back into; a subscription an
// earlier connection left at the server still counts (Detach). The consumer's next pull is
// delivered those messages at once rather than after SessionConsumerAckWait, in the server's own
// order; a restart of the consumer at its ack floor (RestartAtFloor) delivers them in stream
// order.
// Its error carries every half of what can go wrong: the detach, the naks, as how many of them
// failed and the first of their errors, and the messages the bound left unanswered
// (ErrSessionConsumerBound). Every message is tried whatever the others did, until the bound
// runs out.
func (p *SessionPull) Release(ctx context.Context, bound ConsumerBound) (int, error) {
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
	returned, nakErr := ReturnMessages(fmt.Sprintf("the pull of consumer %q", p.name), held, bound)
	return returned, errors.Join(detachErr, nakErr)
}

// ReturnMessages naks every one of ackers with no delay, so the server delivers those messages
// again at once rather than once the consumer's ack wait (SessionConsumerAckWait) has passed, and
// reports how many of them it returned. Every message is tried whatever the others did, each only
// while bound holds, which it reads just before that message's nak (nil bounds nothing): once the
// bound has run out it naks none of the rest, leaves them unanswered, and says how many it left
// (ErrSessionConsumerBound). whose is the phrase the error names the holder of the messages by -- a
// consumer's pull, a session's relay -- so that the two halves of one hand-over read apart in a
// log; the error carries the package's own prefix itself, so no caller spells it.
func ReturnMessages(whose string, ackers []SessionAcker, bound ConsumerBound) (int, error) {
	returned, failed := 0, 0
	var firstErr, past error
	for i, acker := range ackers {
		if bound != nil && bound() <= 0 {
			past = fmt.Errorf("%w: %s left %d of the %d messages it held unanswered", ErrSessionConsumerBound, whose, len(ackers)-i, len(ackers))
			break
		}
		if err := acker.NakWithDelay(0); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		returned++
	}
	var naks error
	if failed > 0 {
		naks = fmt.Errorf("bus: %s could not return %d of the messages it held; the first failed with: %w", whose, failed, firstErr)
	}
	return returned, errors.Join(naks, past)
}
