package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

const outboxInboxCheckEvery = 2 * time.Second

const firstProbeWait = 5 * time.Second

// ReplyPathState is the state of the reply path's subscription in the current life of its
// connection: ReplyNotSubscribed with no life, or with a subscription not yet sent; ReplyPending once
// it is sent; ReplyConfirmed once the server's grant admitted the whole inbox; ReplyRefused, which
// only a new life ends.
type ReplyPathState uint8

const (
	ReplyNotSubscribed ReplyPathState = iota
	ReplyPending
	ReplyConfirmed
	ReplyRefused
)

// ReplyOutcome is a settled outcome of the subscription: nil while none has settled,
// ConfirmedOutcome or RefusedOutcome.
type ReplyOutcome interface{ replyOutcome() }

// ConfirmedOutcome is the server's confirmation of the subscription on the whole inbox.
type ConfirmedOutcome struct{}

// RefusedOutcome is the server's refusal of a subscription under the inbox.
type RefusedOutcome struct{ Reason string }

func (ConfirmedOutcome) replyOutcome() {}

func (RefusedOutcome) replyOutcome() {}

// ReplyPathStatus is the reply path's state as the probes read it. Up says that a life of the current
// connection has begun and not ended, and State is that life's. Settled is the last settled outcome
// across lives and connections. EverConfirmed stays true for the process's life once any life was
// confirmed.
type ReplyPathStatus struct {
	Up            bool
	State         ReplyPathState
	Settled       ReplyOutcome
	EverConfirmed bool
}

// Ready is the gating probes' answer. Once a life was confirmed it is ready for good: a grant
// withdrawn later stops the outbox alone, and probes that followed it would take every replica out
// of service at once. Until then a refusal is not ready, which holds a release back whose grant
// lacks the inbox, and with nothing settled ReplyPending is not ready and every other state is.
func (s ReplyPathStatus) Ready() bool {
	if s.EverConfirmed {
		return true
	}
	_, refused := s.Settled.(RefusedOutcome)
	return !refused && s.State != ReplyPending
}

// ReplyPathHooks are test hooks, given to DialReplyPath through WithReplyPathHooks. Production
// passes none. ConfirmationStarts runs on the reply path's goroutine before every probe's SUB, the
// dial's first and each retry and resend included. RefusalsHeld, while open, keeps each refusal
// callback in a buffer, applied in order once it closes; the goroutine keeps running meanwhile.
type ReplyPathHooks struct {
	ConfirmationStarts func()
	RefusalsHeld       <-chan struct{}
}

// WithReplyPathHooks gives DialReplyPath its test hooks. Every other dial ignores them.
func WithReplyPathHooks(hooks ReplyPathHooks) ConnectOption {
	return clientOption(func(o *connectOpts) { o.replyPathHooks = hooks })
}

// ReplyPath is the outbox's reply path: a NATS connection of its own under an inbox prefix of its
// own, and the subscription on that whole inbox (<inbox>.>) that hears the stream's answers to the
// outbox's sends. For each life of the connection it holds that subscription in one of four
// states (ReplyPathState), and the outcome last settled across lives (ReplyOutcome), under a lock
// of its own that no nats.go call runs under. It gives named operations only: its status, its
// fence, a window on its connection, the reads that decide what the outbox sends (NextStoredMessage,
// NextKeptMessage, ReadKeptRoleCursor, StreamID and single keys through a KeyReader) and its close;
// no connection, JetStream context, subscription or KeyValue.
//
// A probe confirms each life: a fresh SubscribeSync on <inbox>.>, a flush within
// coreSendAnswerWait and a read of the probe's own record, which the server's refusal reaches
// before the flush's answer (nats.PermissionErrOnSubscribe). Where no subscribe deny of the grant
// overlaps the inbox, the server admits <inbox>.> only under a grant that admits every reply
// subscription the outbox's sends take under the inbox; it checks a deny against the probe's whole
// filter, so a deny under the inbox can admit the probe and refuse a reply subscription it covers.
// A probe the server admits confirms the life; a probe it refuses, or a refusal callback that names
// a subscription under the inbox, refuses it. A probe's result counts only in the life it was sent
// in, while the life its connection was pinned to is still current once the reports nats.go queued
// of that connection are taken (connLife.settle), and only if no refusal, resend or new life came
// after its send. A life whose probe settled nothing is probed again every
// outboxInboxCheckEvery. A refusal ends only with a new life: in a refused life the probe runs
// again every outboxInboxCheckEvery, and once the grant admits it the reply path reconnects, since
// the server also dropped nats.go's own reply subscriptions, which only a new life sends again. It
// also reconnects each time a life has been refused for about refusedRepliesReopenEvery, since a
// server that signs clients in through a callout fixes their rights at the sign-in: no probe of that
// life shows a grant that came after it.
//
// The lives come from the client's own record of its installed connection and of that
// connection's callbacks, in nats.go's queue order: a refusal counts in the life whose callbacks
// it falls between, and an event of any connection but the installed one changes nothing.
type ReplyPath struct {
	client     *Client
	conn       replyConn
	inbox      string
	clk        clock.Clock
	lines      *callbackLines
	hooks      ReplyPathHooks
	observer   *connectionObserver
	ctx        context.Context
	cancel     context.CancelFunc
	wake       chan struct{}
	probed     chan struct{}
	probedOnce sync.Once
	tryFailed  chan struct{}
	failedOnce sync.Once
	running    sync.WaitGroup

	mu      sync.Mutex
	rec     replyRecord
	changed chan struct{}
	holding bool
	held    []replyEvent
}

type connectionObserver struct {
	installed func(nc *nats.Conn, up bool)
	began     func(nc *nats.Conn)
	ended     func(nc *nats.Conn)
	refused   func(nc *nats.Conn, subject, reason string)
	tryFailed func()
}

type replyConn interface {
	Current(ctx context.Context) (pinnedConn, error)
}

type pinnedConn interface {
	Conn() *nats.Conn
	Life() <-chan struct{}
	SubscribeSync(subject string) (probeSub, error)
	FlushTimeout(time.Duration) error
	ForceReconnect() error
	Settle()
}

type probeSub interface {
	NextMsg(time.Duration) (*nats.Msg, error)
	Unsubscribe() error
}

// SharedInbox is a fresh inbox under _INBOX., where the grant of every session publishes.
func SharedInbox() string { return nats.NewInbox() }

// DialReplyPath connects the outbox's own connection under inbox, with
// nats.PermissionErrOnSubscribe in the client's connection settings, so every redial carries it,
// and gives observe each acknowledged send's round trip (Client.ObserveAcknowledgedSends).
//
// Under an inbox beneath _INBOX. (SharedInbox) a session can answer a send in the stream's place,
// and a fast batch takes any message on its inbox as the stream's answer, so every window of such a
// reply path refuses each batch with nothing sent (ErrSharedInboxTakesNoBatch): its messages go by
// single publishes.
//
// It refuses, before any dial, an empty inbox, all of _INBOX. itself, and an inbox QuotedAsItIs does
// not hold, whose refusal would never reach the probe's own record.
//
// When the dial's first attempt connected, DialReplyPath returns once the first life's first probe
// has run, at most firstProbeWait after the dial, so a caller never reads a state from before that
// probe; a probe that has not settled by then leaves ReplyPending, which is not ready. With NATS down
// it returns once nats.go has reported its first failed try, ReplyNotSubscribed with nothing settled.
// It asks nats.go for no state of the connection, since each try in the background holds nats.go's lock
// until the try ends.
func DialReplyPath(urls []string, inbox string, observe func(time.Duration), opts ...ConnectOption) (*ReplyPath, error) {
	if inbox == "" || strings.HasPrefix(nats.InboxPrefix, inbox) {
		return nil, fmt.Errorf("bus: the reply path's inbox %q is not one of its own", inbox)
	}
	if !QuotedAsItIs(inbox) {
		return nil, fmt.Errorf("bus: the reply path's inbox %q holds a rune the server quotes in a refusal, which nats.go would not match to the probe", inbox)
	}
	settings := parseConnectOptions(opts)
	rp := openReplyPath(inbox, settings.clock, settings.logger, settings.replyPathHooks)
	settings.inboxPrefix = inbox
	settings.permissionErrOnSubscribe = true
	settings.observer = rp.observer
	client, err := newClient(urls, false, settings)
	if err != nil {
		rp.cancel()
		return nil, err
	}
	client.ObserveAcknowledgedSends(observe)
	rp.client = client
	rp.start(clientReplyConn{client: client})
	rp.awaitFirstProbe()
	return rp, nil
}

// QuotedAsItIs reports whether strconv.Quote leaves subject as it is between its quotes. The server
// names a refused subscription quoted, and nats.go matches that name to the subscription's subject
// as it is, so the server's refusal of a subject this does not hold, one holding a double quote, a
// backslash, a rune that does not print such as U+200B, or a byte that is not UTF-8, never reaches
// that subscription's own record.
func QuotedAsItIs(subject string) bool {
	quoted := strconv.Quote(subject)
	return quoted[1:len(quoted)-1] == subject
}

func newReplyPath(conn replyConn, inbox string, clk clock.Clock, logger *slog.Logger) *ReplyPath {
	rp := openReplyPath(inbox, clk, logger, ReplyPathHooks{})
	rp.start(conn)
	return rp
}

func openReplyPath(inbox string, clk clock.Clock, logger *slog.Logger, hooks ReplyPathHooks) *ReplyPath {
	ctx, cancel := context.WithCancel(context.Background())
	rp := &ReplyPath{
		inbox:     inbox,
		clk:       clk,
		lines:     newCallbackLines(logger, "dispatch-outbox"),
		hooks:     hooks,
		ctx:       ctx,
		cancel:    cancel,
		wake:      make(chan struct{}, 1),
		probed:    make(chan struct{}),
		tryFailed: make(chan struct{}),
		changed:   make(chan struct{}),
		holding:   hooks.RefusalsHeld != nil,
	}
	rp.observer = &connectionObserver{
		installed: func(nc *nats.Conn, up bool) { rp.handle(replyEvent{kind: lifeInstalled, conn: nc, up: up}) },
		began:     func(nc *nats.Conn) { rp.handle(replyEvent{kind: lifeBegan, conn: nc}) },
		ended:     func(nc *nats.Conn) { rp.handle(replyEvent{kind: lifeEnded, conn: nc}) },
		refused:   rp.refused,
		tryFailed: func() { rp.failedOnce.Do(func() { close(rp.tryFailed) }) },
	}
	return rp
}

func (rp *ReplyPath) start(conn replyConn) {
	rp.conn = conn
	rp.running.Go(rp.run)
	if held := rp.hooks.RefusalsHeld; held != nil {
		rp.running.Go(func() { rp.releaseRefusals(held) })
	}
}

func (rp *ReplyPath) awaitFirstProbe() {
	bound := rp.clk.NewTimer(firstProbeWait)
	defer bound.Stop()
	select {
	case <-rp.probed:
	case <-rp.tryFailed:
	case <-bound.C():
	}
}

// Status is the reply path's state, read under its own lock alone.
func (rp *ReplyPath) Status() ReplyPathStatus {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return rp.rec.status()
}

// Connected is the fence of the outbox's sends: the subscription is confirmed in a life that is
// still current, both by the connection's callbacks and by the life its probe's connection was
// pinned to once the reports nats.go queued of that connection are taken (connLife.settle). After
// a reconnect it stays false from the old life's end until the new life is confirmed, even while
// the old life's callbacks lag the reconnected socket. It takes no lock of nats.go's, and waits for
// the queued reports outside the reply path's own lock.
func (rp *ReplyPath) Connected() bool {
	return rp.confirmedLife() != 0
}

func (rp *ReplyPath) confirmedLife() uint64 {
	pin, life := rp.confirmedPin()
	if pin != nil {
		pin.Settle()
		if settled, after := rp.confirmedPin(); settled != nil && after == life {
			return life
		}
	}
	return 0
}

func (rp *ReplyPath) confirmedPin() (pinnedConn, uint64) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if r := rp.rec; r.up && r.state == ReplyConfirmed && r.pin != nil && lifeCurrent(r.pin.Life()) {
		return r.pin, r.life
	}
	return nil, 0
}

// ConnectionChanged returns a channel closed at the reply path's next change of status.
func (rp *ReplyPath) ConnectionChanged() <-chan struct{} {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return rp.changed
}

// WindowUntil is Client.WindowUntil on the reply path's connection with Connected as the window's
// fence: each publish and request of the window asks it immediately before its write, and each
// batch before its first message, and a shut fence refuses the send with ErrReplyPathShut, nothing
// sent. Probe asks nothing. Under a shared inbox the window refuses each batch (DialReplyPath).
func (rp *ReplyPath) WindowUntil(deadline func() time.Time) Sender {
	w := rp.client.fencedWindowUntil(deadline, rp.Connected)
	w.sharedInbox = strings.HasPrefix(rp.inbox, nats.InboxPrefix)
	return w
}

// PublishAutomaticEnvelope stores the notification with a permit on the reply path's connection.
func (rp *ReplyPath) PublishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep) (StoredAck, error) {
	return rp.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, time.Time{}, nil)
}

// PublishAutomaticEnvelopeWithin uses Client.PublishAutomaticEnvelopeWithin's forward bound on the
// reply path's connection.
func (rp *ReplyPath) PublishAutomaticEnvelopeWithin(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep, forwardBound time.Duration) (StoredAck, error) {
	return rp.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, time.Now().Add(forwardBound), nil)
}

// PublishAutomaticEnvelopeUntil checks the publisher's current deadline before writing a
// notification with a permit. A nil deadline leaves only the caller's context and publish bound.
func (rp *ReplyPath) PublishAutomaticEnvelopeUntil(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep, deadline func() time.Time) (StoredAck, error) {
	return rp.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, time.Time{}, deadline)
}

func (rp *ReplyPath) publishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep, forwardDeadline time.Time, deadline func() time.Time) (StoredAck, error) {
	checkDeadline := func() error {
		if deadline != nil && !rp.client.windowTime().Now().Before(deadline()) {
			return ErrWindowDeadline
		}
		return nil
	}
	if err := checkDeadline(); err != nil {
		return StoredAck{}, unsentBy(err)
	}
	life := rp.confirmedLife()
	if life == 0 {
		return StoredAck{}, unsentBy(ErrReplyPathShut)
	}
	beforePublish := func() error {
		if rp.confirmedLife() != life {
			return ErrReplyPathShut
		}
		return checkDeadline()
	}
	return rp.client.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, forwardDeadline, beforePublish)
}

// RelayFrameTooLarge measures a relay frame against the reply path's connection.
func (rp *ReplyPath) RelayFrameTooLarge(subject string, item contracts.Envelope, messageID string, keep Keep) error {
	return rp.client.RelayFrameTooLarge(subject, item, messageID, keep)
}

// FirstCopyTooLarge measures an envelope's first copy against the reply path's connection.
func (rp *ReplyPath) FirstCopyTooLarge(item contracts.Envelope, messageID string, keep Keep) error {
	return rp.client.FirstCopyTooLarge(item, messageID, keep)
}

// Close ends the reply path's goroutine and closes its connection.
func (rp *ReplyPath) Close() {
	rp.cancel()
	if rp.client != nil {
		rp.client.Close()
	}
	rp.running.Wait()
}

func (rp *ReplyPath) refused(nc *nats.Conn, subject, reason string) {
	if !strings.HasPrefix(subject, rp.inbox+".") {
		return
	}
	rp.mu.Lock()
	ev := replyEvent{kind: refusalCalled, conn: nc, life: rp.rec.life, subject: subject, reason: reason}
	if rp.holding {
		rp.held = append(rp.held, ev)
		rp.mu.Unlock()
		return
	}
	work := rp.applyLocked(ev)
	rp.mu.Unlock()
	rp.wakeFor(work)
}

func (rp *ReplyPath) releaseRefusals(held <-chan struct{}) {
	select {
	case <-held:
	case <-rp.ctx.Done():
		return
	}
	rp.mu.Lock()
	rp.holding = false
	for _, ev := range rp.held {
		rp.applyLocked(ev)
	}
	rp.held = nil
	work := rp.rec.work()
	rp.mu.Unlock()
	rp.wakeFor(work)
}

func (rp *ReplyPath) handle(ev replyEvent) {
	rp.mu.Lock()
	work := rp.applyLocked(ev)
	rp.mu.Unlock()
	rp.wakeFor(work)
}

const inboxRefusedLine = "dispatch outbox: the server refused the outbox's inbox"

func (rp *ReplyPath) applyLocked(ev replyEvent) replyWork {
	before := rp.rec.status()
	var work replyWork
	rp.rec, work = rp.rec.apply(ev)
	after := rp.rec.status()
	if after != before {
		close(rp.changed)
		rp.changed = make(chan struct{})
	}
	if after.State == ReplyRefused && before.State != ReplyRefused {
		rp.lines.hand(slog.LevelError, inboxRefusedLine, slog.String("inbox", ev.subject), slog.String("reason", ev.reason))
	}
	return work
}

func (rp *ReplyPath) wakeFor(work replyWork) {
	if work == replyIdle {
		return
	}
	select {
	case rp.wake <- struct{}{}:
	default:
	}
}

func (rp *ReplyPath) run() {
	ticks := clock.NewTicker(rp.clk, outboxInboxCheckEvery, false)
	defer ticks.Stop()
	for rp.ctx.Err() == nil {
		rp.mu.Lock()
		var job replyJob
		rp.rec, job = rp.rec.take()
		rp.mu.Unlock()
		if job.work != replyIdle {
			rp.do(job)
			continue
		}
		select {
		case <-rp.ctx.Done():
		case <-rp.wake:
		case <-ticks.C():
			ticks.Took()
			ticks.Next()
			rp.handle(replyEvent{kind: checkTicked})
		}
	}
}

func (rp *ReplyPath) do(job replyJob) {
	switch job.work {
	case replyPin:
		if pin, err := rp.conn.Current(rp.ctx); err == nil {
			rp.handle(replyEvent{kind: lifePinned, life: job.life, pin: pin})
		}
	case replyReconnect:
		_ = job.pin.ForceReconnect()
	case replyConfirm, replyResend:
		rp.probe(job)
		rp.probedOnce.Do(func() { close(rp.probed) })
	}
}

func (rp *ReplyPath) probe(job replyJob) {
	answered := confirmationAnswered
	if job.work == replyResend {
		answered = resendAnswered
	}
	if starts := rp.hooks.ConfirmationStarts; starts != nil {
		starts()
	}
	whole := rp.inbox + ".>"
	sub, err := job.pin.SubscribeSync(whole)
	if err != nil {
		return
	}
	rp.handle(replyEvent{kind: probeSubscribed, life: job.life})
	flushed := job.pin.FlushTimeout(coreSendAnswerWait)
	_, read := sub.NextMsg(0)
	_ = sub.Unsubscribe()
	outcome, reason := probeAnswer(flushed, read)
	job.pin.Settle()
	rp.handle(replyEvent{kind: answered, life: job.life, seq: job.seq, held: lifeCurrent(job.pin.Life()), outcome: outcome, subject: whole, reason: reason})
}

func probeAnswer(flushed, read error) (probeOutcome, string) {
	switch {
	case errors.Is(read, nats.ErrPermissionViolation):
		return probeRefused, read.Error()
	case flushed != nil:
		return probeUnsettled, ""
	case read == nil || errors.Is(read, nats.ErrTimeout):
		return probeAdmitted, ""
	}
	return probeUnsettled, ""
}

type replyEventKind uint8

const (
	lifeInstalled replyEventKind = iota
	lifeBegan
	lifeEnded
	refusalCalled
	checkTicked
	lifePinned
	probeSubscribed
	confirmationAnswered
	resendAnswered
)

type probeOutcome uint8

const (
	probeUnsettled probeOutcome = iota
	probeAdmitted
	probeRefused
)

type replyEvent struct {
	kind    replyEventKind
	conn    *nats.Conn
	up      bool
	life    uint64
	seq     uint64
	pin     pinnedConn
	held    bool
	outcome probeOutcome
	subject string
	reason  string
}

type replyWork uint8

const (
	replyIdle replyWork = iota
	replyPin
	replyConfirm
	replyResend
	replyReconnect
)

type replyJob struct {
	work replyWork
	life uint64
	seq  uint64
	pin  pinnedConn
}

type replyRecord struct {
	conn         *nats.Conn
	up           bool
	life         uint64
	seq          uint64
	barrier      uint64
	state        ReplyPathState
	settled      ReplyOutcome
	confirmed    bool
	pin          pinnedConn
	pinDue       bool
	probeDue     bool
	reconnectDue bool
	refusedTicks int
}

func (r replyRecord) apply(ev replyEvent) (replyRecord, replyWork) {
	r.seq++
	switch ev.kind {
	case lifeInstalled:
		if ev.conn != r.conn {
			r = r.ended()
			r.conn = ev.conn
		}
		if ev.up && !r.up {
			r = r.began()
		}
	case lifeBegan:
		if ev.conn == r.conn && !r.up {
			r = r.began()
		}
	case lifeEnded:
		if ev.conn == r.conn && r.up {
			r = r.ended()
		}
	case refusalCalled:
		if ev.conn == r.conn && r.up && ev.life == r.life {
			r = r.refused(ev.reason)
		}
	case checkTicked:
		if r.up {
			if r.state == ReplyRefused {
				r.refusedTicks++
			}
			if time.Duration(r.refusedTicks)*outboxInboxCheckEvery >= refusedRepliesReopenEvery {
				r.refusedTicks, r.reconnectDue = 0, true
			}
			r.pinDue = r.pinDue || r.pin == nil
			r.probeDue = r.probeDue || (r.pin != nil && r.state != ReplyConfirmed)
		}
	case lifePinned:
		if r.up && ev.life == r.life && r.pin == nil && ev.pin.Conn() == r.conn {
			r.pin, r.probeDue = ev.pin, true
		}
	case probeSubscribed:
		if r.up && ev.life == r.life && r.state == ReplyNotSubscribed {
			r.state = ReplyPending
		}
	case confirmationAnswered, resendAnswered:
		if !r.counts(ev) {
			break
		}
		if ev.kind == resendAnswered {
			r.barrier = r.seq
		}
		switch {
		case ev.outcome == probeRefused:
			r = r.refused(ev.reason)
		case ev.outcome != probeAdmitted:
		case r.state == ReplyRefused:
			r.reconnectDue = true
		default:
			r.state, r.settled, r.confirmed = ReplyConfirmed, ConfirmedOutcome{}, true
		}
	}
	return r, r.work()
}

func (r replyRecord) began() replyRecord {
	r.life++
	r.up, r.state, r.pin = true, ReplyNotSubscribed, nil
	r.pinDue, r.probeDue, r.reconnectDue, r.refusedTicks = true, false, false, 0
	r.barrier = r.seq
	return r
}

func (r replyRecord) ended() replyRecord {
	r.up, r.state, r.pin = false, ReplyNotSubscribed, nil
	r.pinDue, r.probeDue, r.reconnectDue, r.refusedTicks = false, false, false, 0
	return r
}

func (r replyRecord) refused(reason string) replyRecord {
	r.state, r.settled = ReplyRefused, RefusedOutcome{Reason: reason}
	r.barrier = r.seq
	return r
}

func (r replyRecord) counts(ev replyEvent) bool {
	return r.up && ev.held && ev.life == r.life && ev.seq >= r.barrier
}

func (r replyRecord) status() ReplyPathStatus {
	return ReplyPathStatus{Up: r.up, State: r.state, Settled: r.settled, EverConfirmed: r.confirmed}
}

func (r replyRecord) work() replyWork {
	switch {
	case !r.up:
		return replyIdle
	case r.pin == nil:
		if r.pinDue {
			return replyPin
		}
		return replyIdle
	case r.reconnectDue:
		return replyReconnect
	case !r.probeDue, r.state == ReplyConfirmed:
		return replyIdle
	case r.state == ReplyRefused:
		return replyResend
	}
	return replyConfirm
}

func (r replyRecord) take() (replyRecord, replyJob) {
	job := replyJob{work: r.work(), life: r.life, seq: r.seq, pin: r.pin}
	switch job.work {
	case replyPin:
		r.pinDue = false
	case replyReconnect:
		r.probeDue, r.reconnectDue = false, false
	case replyConfirm, replyResend:
		r.probeDue = false
	}
	return r, job
}

type clientReplyConn struct{ client *Client }

func (c clientReplyConn) Current(ctx context.Context) (pinnedConn, error) {
	pinned, err := c.client.pinLife(ctx, nil, nil)
	if err != nil {
		return nil, err
	}
	return livePin{pinned}, nil
}

type livePin struct{ pinnedLife }

func (p livePin) Conn() *nats.Conn { return p.conn }

func (p livePin) Life() <-chan struct{} { return p.life }

func (p livePin) SubscribeSync(subject string) (probeSub, error) {
	sub, err := p.conn.SubscribeSync(subject)
	if err != nil {
		return nil, err
	}
	return sub, nil
}

func (p livePin) FlushTimeout(timeout time.Duration) error { return p.conn.FlushTimeout(timeout) }

func (p livePin) ForceReconnect() error { return p.conn.ForceReconnect() }

func (p livePin) Settle() { p.lives.settle() }
