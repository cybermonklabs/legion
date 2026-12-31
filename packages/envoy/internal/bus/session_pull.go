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
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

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
	sessionPullMaxBytes   = int64(1 << 62)

	sessionPullUntakenWait     = 50 * time.Millisecond
	sessionPullUntakenWaitMax  = time.Second
	sessionPullUntakenReadWait = time.Second
)

var ErrSessionPullStalled = errors.New("bus: the session consumer's pull heard nothing from the server")

var ErrSessionPullReconnected = errors.New("bus: the session consumer's pull request was lost with its connection")

var ErrSessionPullStopped = errors.New("bus: the session consumer's pulls were stopped (SessionConsumers.StopPulls), so it sends no more pull requests")

var errSessionPullLateConfirmation = errors.New("the inbox drain was not confirmed before nats.go's initial flush bound")

type SessionPull struct {
	watch                        connWatch
	consumers                    *SessionConsumers
	sub                          *nats.Subscription
	sessionID, name, next, inbox string
	lineage                      string
	own                          *natsconn.OwnDeliveries
	request                      sessionPullRequest
	logger                       *slog.Logger
	remaining                    int
	deferred                     bool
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
	reply       string
	handled     atomic.Int64
	stopped     atomic.Bool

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
	MaxBytes  int64         `json:"max_bytes"`
}

// PullOption changes how a pull starts (SessionConsumers.Pull).
type PullOption func(*SessionPull)

// PullRequeued has the pull's first request ask for exactly n messages: those that the restart
// before it had the server put back (SessionConsumerStart.Requeued). The server delivers those
// without a search of the stream, and a request for more would start one behind them.
func PullRequeued(n int) PullOption {
	return func(p *SessionPull) { p.request.Batch = max(n, 1) }
}

// PullInbox has the pull subscribe to every subject one token below lineage, and name a subject of
// its own there as the reply of each request it sends, where the pull would take a new inbox of the
// connection. A delivery of any request whose reply is below lineage, an earlier pull's or another
// process's, then reaches this pull too; a status (an expiry, a heartbeat) reaches it only from its
// own last request.
func PullInbox(lineage string) PullOption {
	return func(p *SessionPull) { p.lineage = lineage }
}

// PullDeferred has Pull subscribe to the pull's inbox and send no request: the caller sends the
// first with Adopt. What a request already waiting on that inbox takes reaches the pull from the
// subscription on, so a restart that keeps such a request (RestartAdopting) reads the consumer
// after it.
func PullDeferred() PullOption {
	return func(p *SessionPull) { p.deferred = true }
}

// Adopt begins a pull that PullDeferred started before the restart that answered start kept its
// consumer. The pull hands on copies, those of the deliveries the restart held (start.HeldThrough)
// first, and asks for the messages the restart put back (start.Requeued), or for one. It first
// reads what its connection holds, and of the deliveries it received until then it drops each of a
// consumer sequence the restart read (start.ReadDelivered), as one an earlier pull handed on or one
// the restart put back, but only where a read of the consumer after them finds the one the restart
// read, created at start.CreatedAt: a consumer made again under the same name delivers from
// consumer sequence 1 again, messages the restart never read. Where that read fails it drops none.
// It drops no delivery it receives later. A later delivery of a message it handed on a copy of, which
// the server makes once the message's ack wait passes or a relay gives it back, it hands on again, as
// the server's redelivery of any message: the session drops a message it already has by its id.
func (p *SessionPull) Adopt(ctx context.Context, start SessionConsumerStart, copies []*nats.Msg) error {
	if start.HeldThrough == 0 {
		copies = nil
	}
	read, through, err := p.restartRead(ctx, start)
	if err != nil {
		return err
	}
	p.seed(copies, start.HeldThrough, read, through)
	return p.begin(ctx, start.Requeued)
}

func (p *SessionPull) begin(ctx context.Context, requeued int) error {
	p.request.Batch = max(requeued, 1)
	return p.pull(ctx)
}

func (p *SessionPull) restartRead(ctx context.Context, start SessionConsumerStart) (read int, through uint64, err error) {
	through = max(start.HeldThrough, start.ReadDelivered)
	if through == 0 {
		return 0, 0, nil
	}
	if err := p.readQueued(ctx); err != nil {
		return 0, 0, err
	}
	p.mu.Lock()
	read = len(p.queue)
	judged := slices.ContainsFunc(p.queue, func(msg *nats.Msg) bool { return deliveredThrough(msg, through) })
	p.mu.Unlock()
	if !judged {
		return 0, 0, nil
	}
	reading, cancel := context.WithTimeout(ctx, SessionConsumerCallTimeout)
	defer cancel()
	info, err := p.consumers.standing(reading, p.name)
	if err != nil || !info.Created.Equal(start.CreatedAt) {
		return 0, 0, nil
	}
	return read, through, nil
}

func (p *SessionPull) readQueued(ctx context.Context) error {
	bounded, cancel := context.WithTimeout(ctx, flushWait)
	defer cancel()
	if err := flushUnder(bounded, p.watch.conn); err != nil {
		return fmt.Errorf("bus: the pull of consumer %q could not read what reached its connection before its adoption: %w", p.name, err)
	}
	tick := time.NewTicker(sessionPullDrainPoll)
	defer tick.Stop()
	for {
		pending, _, err := p.sub.Pending()
		if err != nil {
			return fmt.Errorf("bus: the inbox subscription of the pull of consumer %q ended before its adoption: %w", p.name, err)
		}
		delivered, err := p.sub.Delivered()
		if err != nil {
			return fmt.Errorf("bus: the inbox subscription of the pull of consumer %q ended before its adoption: %w", p.name, err)
		}
		if pending == 0 && delivered == p.handled.Load() {
			return nil
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("bus: the pull of consumer %q had not handled what reached its connection before its adoption: %w", p.name, bounded.Err())
		case <-tick.C:
		}
	}
}

func deliveredThrough(msg *nats.Msg, through uint64) bool {
	if status, _ := pullStatus(msg); status != "" {
		return false
	}
	meta, err := msg.Metadata()
	return err == nil && meta.Sequence.Consumer <= through
}

func (p *SessionPull) seed(msgs []*nats.Msg, held uint64, read int, through uint64) {
	p.mu.Lock()
	copied := map[uint64]bool{}
	var front []sequencedMsg
	for _, msg := range msgs {
		if meta, own := p.own.Of(msg); own && meta.Sequence.Consumer <= held && !copied[meta.Sequence.Stream] {
			copied[meta.Sequence.Stream] = true
			front = append(front, sequencedMsg{meta.Sequence.Stream, &nats.Msg{Subject: msg.Subject, Reply: msg.Reply, Header: msg.Header, Data: msg.Data, Sub: p.sub}})
		}
	}
	slices.SortFunc(front, func(a, b sequencedMsg) int { return cmp.Compare(a.seq, b.seq) })
	queue := make([]*nats.Msg, 0, len(front)+len(p.queue))
	for _, msg := range front {
		queue = append(queue, msg.msg)
	}
	for index, msg := range p.queue {
		if index < read && deliveredThrough(msg, through) {
			continue
		}
		queue = append(queue, msg)
	}
	p.queue = queue
	p.mu.Unlock()
	p.wakeNext()
}

// Pull starts a pull of sessionID's consumer name. Its first request asks for one message, or for
// what PullRequeued names, so a session that answers nothing normally costs the server no search past
// its first unread message. Once the session answered a frame of the pull (FrameSent, FrameAnswered),
// each request asks for sessionPullBatch messages. Until then the pull sends no request while a
// frame waits for its answer, asks for twice as many after a request that was filled, and for as
// many again after one that ran out. It sends the next request once the server ends the one before
// on that request's own reply subject: each request names a byte limit that no sessionPullBatch
// messages reach, so the server answers a filled request with 409 Batch Completed, and one that ran
// out with 408 at its expiry, 409 Leadership Change or 409 Message Size Exceeds MaxBytes. Where the
// server ends a request with no answer, Next fails with ErrSessionPullStalled once it has heard
// nothing for its stall bound: two heartbeats, unless SetPullStall sets another.
// After StopPulls, and until AllowPulls, it fails with ErrSessionPullStopped.
func (s *SessionConsumers) Pull(ctx context.Context, sessionID, name string, options ...PullOption) (*SessionPull, error) {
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
		watch: watch, consumers: s, sessionID: sessionID, name: name, next: consumerAPI("MSG.NEXT", name), inbox: conn.NewInbox(),
		request: sessionPullRequest{Batch: 1, Expires: s.pullExpires, Heartbeat: s.pullHeartbeat, MaxBytes: cmp.Or(s.pullMaxBytes, sessionPullMaxBytes)},
		logger:  s.logger, heartbeat: s.pullHeartbeat, stall: cmp.Or(s.pullStall, 2*s.pullHeartbeat),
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
	if p.lineage != "" {
		p.inbox = p.lineage + ".*"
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
	if !s.trackPull(p) {
		p.stopWithinLockWait()
		return nil, fmt.Errorf("%w: consumer %q", ErrSessionPullStopped, name)
	}
	if p.deferred {
		flushCtx, cancel := context.WithTimeout(ctx, flushWait)
		defer cancel()
		if err := flushUnder(flushCtx, conn); err != nil {
			p.stopWithinLockWait()
			return nil, fmt.Errorf("bus: the server did not confirm the inbox subscription of the pull of consumer %q: %w", name, err)
		}
		return p, nil
	}
	if err := p.pull(ctx); err != nil {
		p.Stop()
		return nil, err
	}
	return p, nil
}

func (p *SessionPull) receive(msg *nats.Msg) {
	defer p.handled.Add(1)
	if p.stopped.Load() {
		return
	}
	status, _ := pullStatus(msg)
	if status == "" {
		if _, own := p.own.Of(msg); !own {
			return
		}
	}
	p.mu.Lock()
	if status != "" && p.lineage != "" && msg.Subject != p.reply {
		p.mu.Unlock()
		return
	}
	p.heard = p.clock.Now()
	p.heardServer, p.serverHeard = p.heard, true
	if status != pullStatusHeartbeat {
		p.queue = append(p.queue, msg)
	} else if look, told := sessionLookOf(msg.Header); told {
		p.looked = look
	}
	p.mu.Unlock()
	p.wakeNext()
}

func (p *SessionPull) wakeNext() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// FrameSent tells the pull that the session is sent a frame of a message the pull handed on. Until
// the session has answered a frame of the pull, the pull sends no request while a frame waits for its
// answer (FrameAnswered), and it sets no limit to that wait: a relay ends the pull at its receipt
// deadline.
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
		if p.watch.lost() {
			return p.lostErr()
		}
		if p.beforeWait != nil {
			p.beforeWait()
		}
		select {
		case <-p.wake:
		case <-p.watch.life:
		case <-p.watch.changed:
		case <-ctx.Done():
			return ctx.Err()
		}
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
	pullBatchCompleted     = "Batch Completed"
	pullBytesExceeded      = "Message Size Exceeds MaxBytes"
)

func pullStatus(msg *nats.Msg) (status, description string) {
	if msg.Reply != "" {
		return "", ""
	}
	return msg.Header.Get("Status"), msg.Header.Get("Description")
}

func (p *SessionPull) pull(ctx context.Context) error {
	reply := p.inbox
	if p.lineage != "" {
		reply = p.lineage + "." + nuid.Next()
	}
	var request PullRequest
	if p.observer != nil {
		kind := PullRequestRenewal
		if p.requests == 0 {
			kind = PullRequestFirst
		}
		request = PullRequest{Origin: p.origin, Consumer: p.name, Inbox: reply, Ordinal: p.requests + 1, Kind: kind}
		p.observer.BeforeRequest(ctx, request)
	}
	if err := p.mayRequest(ctx); err != nil {
		return err
	}
	if p.stopped.Load() {
		return fmt.Errorf("%w: consumer %q", ErrSessionPullStopped, p.name)
	}
	p.requests++
	p.mu.Lock()
	p.heard = p.clock.Now()
	p.reply = reply
	if p.answered {
		p.request.Batch = sessionPullBatch
	}
	p.mu.Unlock()
	body, err := json.Marshal(p.request)
	if err == nil {
		err = Reconnecting(p.watch.conn.PublishRequest(p.next, reply, body))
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

// Next hands over the consumer's next message, and sends the pull's next request once the server
// ended the one before on that request's own reply subject: a 409 Batch Completed once it was
// filled, a 408 at its expiry, a 409 Leadership Change or Message Size Exceeds MaxBytes, or a 503
// where no server took it. A server can answer 503 for a consumer it does not hold, and also for
// one it holds while the consumer's leader changes: a new leader can answer reads of the consumer
// before it takes pull requests, and the other servers hear that it takes them only over their
// routes. So at a 503 the pull reads the consumer, for at most a second, and ends with
// ErrSessionConsumerNotFound only where the read finds no consumer. Where the read finds it, or
// fails, as it can while the consumer has no leader, the pull sends its next request after a wait
// that doubles from 50 ms up to a second. Once its requests have gone untaken for two heartbeat
// intervals since the first 503, it ends with ErrSessionPullStalled: a wait ends at that bound at
// the latest, and the pull sends no request past it, also where an observer's BeforeRequest holds
// the request past it. The pull keeps the wait and the bound past a call that its context ends: its
// next call waits out the rest of the wait, or ends stalled, before it sends a request. A loss of
// the pull's connection during the read or the wait ends it with ErrSessionPullReconnected. So does
// a loss that the pull finds just before it sends its next request, after an observer's
// BeforeRequest, once the connection that replaced the lost one has connected, where the server
// would hold that request for a pull that has ended; the pull then does not send it. A reconnect
// that completes between that check and the send lets the request out on the new connection: the
// pull hands over any message already delivered for it, and then ends at the loss. While NATS still
// reconnects, nats.go refuses the request, and Next answers ErrReconnecting.
func (p *SessionPull) Next(ctx context.Context) (SessionMessage, error) {
	for {
		if p.remaining == 0 && !p.holdsDelivery() {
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
			return sessionMessageOf(msg)
		case status == pullStatusExpired, status == pullStatusConflict && (description == pullLeadershipChange || description == pullBytesExceeded):
			p.remaining = 0
		case status == pullStatusConflict && description == pullBatchCompleted:
			p.remaining = 0
			p.request.Batch = min(2*p.request.Batch, sessionPullBatch)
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
		ConsumerSeq:  meta.Sequence.Consumer,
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

func (p *SessionPull) holdsDelivery() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, msg := range p.queue {
		if status, _ := pullStatus(msg); status == "" {
			return true
		}
	}
	return false
}

func (p *SessionPull) Stop() {
	p.stopped.Store(true)
	p.consumers.forgetPull(p)
	_ = p.sub.Unsubscribe()
	if p.watch.conn.IsConnected() {
		_ = p.watch.conn.FlushTimeout(sessionPullStopFlush)
	}
}

func (p *SessionPull) stopWithinLockWait() {
	p.stopped.Store(true)
	p.consumers.forgetPull(p)
	endPullSubscriptions([]*SessionPull{p})
}

func endPullSubscriptions(pulls []*SessionPull) {
	ctx, cancel := context.WithTimeout(context.Background(), ConnLockWait)
	defer cancel()
	readWithin(ctx, func() struct{} {
		conns := map[*nats.Conn]bool{}
		for _, p := range pulls {
			_ = p.sub.Unsubscribe()
			conns[p.watch.conn] = true
		}
		for conn := range conns {
			if conn.IsConnected() {
				_ = conn.FlushTimeout(sessionPullStopFlush)
			}
		}
		return struct{}{}
	})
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

// MayLeaveRequest says of a pull that was detached whether its own subscription can still hold its
// last request on the server, which then takes the consumer's next message until it expires
// (SessionConsumers.PullExpires): the server did not confirm the end of the inbox subscription, or
// the connection that carried the request was lost, and the server can hold that connection open
// longer than the client. nats.go reports a loss beside the connection, so a detach on the
// connection that replaced it can end first (connWatch.lost): the count of reconnects says so at
// once. A request of a pull on a lineage (PullInbox) lasts in any case while another subscription
// below the lineage stands, and a pull that subscribes the lineage before its restart reads the
// consumer (PullDeferred) receives what that request takes.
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
	p.consumers.forgetPull(p)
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

func (s *SessionConsumers) trackPull(p *SessionPull) bool {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pullsStopped {
		return false
	}
	if s.pulls == nil {
		s.pulls = map[*SessionPull]struct{}{}
	}
	s.pulls[p] = struct{}{}
	return true
}

func (s *SessionConsumers) forgetPull(p *SessionPull) {
	if s == nil {
		return
	}
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	delete(s.pulls, p)
}

// StopPulls stops each pull of the consumers that was neither stopped nor detached (Pull,
// SessionPull.Stop, SessionPull.Detach), and answers how many it stopped: none takes a delivery
// that reaches it after that or sends another pull request, and each ends its inbox subscription.
// StopPulls waits ConnLockWait for those ends; an end that nats.go's connection lock still holds
// back then, as a reconnect attempt does, or whose flush a link that nats.go still counts as
// connected leaves unanswered, completes without it. Each Pull after it fails with
// ErrSessionPullStopped until AllowPulls. Nil consumers hold no pulls.
func (s *SessionConsumers) StopPulls() int {
	if s == nil {
		return 0
	}
	s.pendingMu.Lock()
	pulls := s.pulls
	s.pulls, s.pullsStopped = nil, true
	s.pendingMu.Unlock()
	stopped := make([]*SessionPull, 0, len(pulls))
	for p := range pulls {
		p.stopped.Store(true)
		stopped = append(stopped, p)
	}
	endPullSubscriptions(stopped)
	return len(stopped)
}

// AllowPulls lets Pull start pulls again after StopPulls.
func (s *SessionConsumers) AllowPulls() {
	if s == nil {
		return
	}
	s.pendingMu.Lock()
	s.pullsStopped = false
	s.pendingMu.Unlock()
}
