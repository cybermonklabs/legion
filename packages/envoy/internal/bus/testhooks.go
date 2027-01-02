//go:build testhooks

package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
)

// NewHubGateForTest is NewHubGate checking rule in place of the hub's own rule, which is unset
// until a release hold or the first fixed build, for a test of a service on the hub.
func NewHubGateForTest(service natsversion.Service, rule natsversion.HubRule, connections ...func() *nats.Conn) *HubGate {
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return rule.Refusal(ctx, service, read)
	}, connections)
}

var firstConnectGate atomic.Pointer[<-chan struct{}]

func awaitFirstConnectGate() {
	if gate := firstConnectGate.Load(); gate != nil {
		<-*gate
	}
}

func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	previous := firstConnectGate.Swap(&gate)
	return func() { firstConnectGate.Store(previous) }
}

// RenewLoginForTest renews the login of r's connection now, as its keeper does (natscred.Renew).
func (r *Rooms) RenewLoginForTest(ctx context.Context) bool {
	return natscred.Renew(ctx, r.client.Connection())
}

func (c *Client) AwaitingConnectionForTest() bool { return c.awaitingFirstConnection() }

var severResetHook atomic.Pointer[func()]

func afterSeverReset() {
	if reset := severResetHook.Load(); reset != nil {
		(*reset)()
	}
}

func AfterSeverResetForTest(reset func()) (restore func()) {
	previous := severResetHook.Swap(&reset)
	return func() { severResetHook.Store(previous) }
}

func (c *Client) streamReadStepForTest(step streamReadStep) {
	if hook := streamReadStepHook.Load(); hook != nil {
		(*hook)(c, step)
	}
}

var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

var heldStateReadBegins atomic.Pointer[func(conn *nats.Conn)]

func beforeHeldStateRead(conn *nats.Conn) {
	if begins := heldStateReadBegins.Load(); begins != nil {
		(*begins)(conn)
	}
}

var definiteAskFlushed atomic.Pointer[func(conn *nats.Conn)]

func afterDefiniteAskFlush(conn *nats.Conn) {
	if flushed := definiteAskFlushed.Load(); flushed != nil {
		(*flushed)(conn)
	}
}

var definiteAskFlushAnswered atomic.Pointer[func(conn *nats.Conn)]

var definiteFlushStarting atomic.Pointer[func(conn *nats.Conn)]

func beforeDefiniteFlush(conn *nats.Conn) {
	if starting := definiteFlushStarting.Load(); starting != nil {
		(*starting)(conn)
	}
}

func afterDefiniteAskFlushAnswered(conn *nats.Conn) {
	if answered := definiteAskFlushAnswered.Load(); answered != nil {
		(*answered)(conn)
	}
}

var definiteAskFlushBegins atomic.Pointer[func(conn *nats.Conn)]

func beforeDefiniteAskFlush(conn *nats.Conn) {
	if begins := definiteAskFlushBegins.Load(); begins != nil {
		(*begins)(conn)
	}
}

var definiteAskPublished atomic.Pointer[func(conn *nats.Conn)]

func afterDefiniteAskPublish(conn *nats.Conn) {
	if published := definiteAskPublished.Load(); published != nil {
		(*published)(conn)
	}
}

var definiteRefusalHeard atomic.Pointer[func(conn *nats.Conn, err error)]

func beforeDefiniteRefusalHeard(conn *nats.Conn, err error) {
	if heard := definiteRefusalHeard.Load(); heard != nil {
		(*heard)(conn, err)
	}
}

var definiteFlushed atomic.Pointer[func(conn *nats.Conn)]

func afterDefiniteFlush(conn *nats.Conn) {
	if flushed := definiteFlushed.Load(); flushed != nil {
		(*flushed)(conn)
	}
}

var definiteRepliesDrop atomic.Pointer[func(subject string)]

func beforeDefiniteRepliesDropForTest(subject string) {
	if drop := definiteRepliesDrop.Load(); drop != nil {
		(*drop)(subject)
	}
}

var definiteInboxRead atomic.Pointer[func(subject string, replies *nats.Subscription)]

func beforeDefiniteInboxReadForTest(subject string, replies *nats.Subscription) {
	if read := definiteInboxRead.Load(); read != nil {
		(*read)(subject, replies)
	}
}

var ownReplyRead atomic.Pointer[func(subject string)]

func beforeOwnReplyReadForTest(subject string) {
	if read := ownReplyRead.Load(); read != nil {
		(*read)(subject)
	}
}

var notificationReplyRead atomic.Pointer[func(consumer, inbox string, replies *notificationReplies)]

func beforeNotificationReplyReadForTest(consumer, inbox string, replies *notificationReplies) {
	if read := notificationReplyRead.Load(); read != nil {
		(*read)(consumer, inbox, replies)
	}
}

var notificationRepliesEmpty atomic.Pointer[func(ctx context.Context, replies *notificationReplies)]

func afterNotificationRepliesEmptyForTest(ctx context.Context, replies *notificationReplies) {
	if empty := notificationRepliesEmpty.Load(); empty != nil {
		(*empty)(ctx, replies)
	}
}

type namingHoldKey struct{}

func beforeNamingForTest(ctx context.Context, err error) {
	if hold, ok := ctx.Value(namingHoldKey{}).(func(error)); ok {
		hold(err)
	}
}

type answerInHandHoldKey struct{}

func answerInHandForTest(ctx context.Context) {
	if hold, ok := ctx.Value(answerInHandHoldKey{}).(func(context.Context)); ok {
		hold(ctx)
	}
}

type testHooks struct {
	lifeEndGate           func()
	afterInstall          func(*nats.Conn)
	reconnectWaitTick     func()
	jetStreamWatchTaken   func()
	watchRead             func(read func() connWatch) connWatch
	beforeStoredSend      func(resend bool)
	beforeRequestSend     func()
	beforeRequestFlush    func()
	beforeRequestWait     func(loss <-chan struct{})
	requestExpiry         func(deadline time.Time) (expired <-chan struct{}, flushSettled func())
	beforeCoreSendFlush   func()
	afterCoreSendFlush    func()
	closedHook            func()
	afterPublishTransport func(topic string, jetStream bool)
	replyPath             ReplyPathHooks
}

func (h testHooks) ofClient() clientTestHooks {
	return clientTestHooks{testHooks: h}
}

type clientTestHooks struct {
	testHooks
	beforeSubjectsKept     func()
	replyWaitBegins        atomic.Pointer[func()]
	beforeConfirmedPublish atomic.Pointer[func(requestCtx context.Context)]
	beforeArm              atomic.Pointer[func(subject string)]
	beforeCoreSubscription atomic.Pointer[func()]
	afterCoreSubscription  atomic.Pointer[func(*nats.Subscription)]
	beforeDefiniteDial     atomic.Pointer[func()]
	definiteDialIn         atomic.Pointer[func(context.Context)]
	definiteOpened         atomic.Pointer[func(*nats.Conn)]
	definiteClose          atomic.Pointer[func(*nats.Conn)]
	definiteFlush          atomic.Pointer[func(*nats.Conn)]
	definiteStatus         atomic.Pointer[func(*nats.Conn)]
	definiteEnd            atomic.Pointer[func(context.Context)]
	definiteSelect         atomic.Pointer[func(context.Context, func() bool)]
	definiteSettle         atomic.Pointer[func(context.Context)]
	definiteRefusedSelect  atomic.Pointer[func(context.Context, func() bool)]
	definiteRefusedWake    atomic.Pointer[func(refusedWake)]
	forwardWaitBound       atomic.Pointer[func(bounded context.Context)]
	forwardRepeatTake      atomic.Pointer[func(queued func() bool)]
	storedReadSelect       atomic.Pointer[func(ctx context.Context, answered func() bool)]
	confirmFlushAnswered   atomic.Pointer[func(subject string)]
}

// WithAfterPublishTransport calls after with each topic's transport once a publish has chosen it.
func WithAfterPublishTransport(after func(topic string, jetStream bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.afterPublishTransport = after })
}

func calledForTest(hook func()) {
	if hook != nil {
		hook()
	}
}

func (h *clientTestHooks) aroundReconnectWaitForTest(wait func(context.Context, <-chan struct{}) error) func(context.Context, <-chan struct{}) error {
	if h.reconnectWaitTick == nil {
		return wait
	}
	return func(ctx context.Context, changed <-chan struct{}) error {
		h.reconnectWaitTick()
		select {
		case <-changed:
			return nil
		default:
			return wait(ctx, changed)
		}
	}
}

func (h *clientTestHooks) jetStreamWatchTakenForTest() { calledForTest(h.jetStreamWatchTaken) }

func (h *clientTestHooks) watchReadForTest(read func() connWatch) func() connWatch {
	if h.watchRead == nil {
		return read
	}
	return func() connWatch { return h.watchRead(read) }
}

func (h *clientTestHooks) beforeStoredSendForTest(resent bool) {
	if !resent && h.beforeStoredSend != nil {
		h.beforeStoredSend(false)
	}
}

func (h *clientTestHooks) beforeStoredResendForTest() {
	if h.beforeStoredSend != nil {
		h.beforeStoredSend(true)
	}
}

func (h *clientTestHooks) beforeRequestSendForTest() { calledForTest(h.beforeRequestSend) }

func (h *clientTestHooks) beforeRequestFlushForTest() { calledForTest(h.beforeRequestFlush) }

func (h *clientTestHooks) beforeRequestWaitForTest(loss <-chan struct{}) {
	if h.beforeRequestWait != nil {
		h.beforeRequestWait(loss)
	}
}

func (c *Client) publishAsyncTimeoutForTest(timeout time.Duration) time.Duration {
	if c.acknowledgesOnTheWall() {
		return timeout
	}
	return 0
}

func (c *Client) orbitAckTimeoutForTest(timeout time.Duration) time.Duration {
	if c.acknowledgesOnTheWall() {
		return timeout
	}
	return time.Hour
}

func (c *Client) acknowledgesOnTheWall() bool {
	_, wall := c.publishAcknowledgementClock.(wallClock)
	return wall
}

type clockedFuture struct {
	nats.PubAckFuture
	ok     chan *nats.PubAck
	failed chan error
}

func (f clockedFuture) Ok() <-chan *nats.PubAck { return f.ok }

func (f clockedFuture) Err() <-chan error { return f.failed }

func (c *Client) aroundAcknowledgedForTest(future nats.PubAckFuture, acknowledged func(nats.PubAckFuture) (StoredAck, time.Time, error)) (StoredAck, time.Time, error) {
	if c.acknowledgesOnTheWall() {
		return acknowledged(future)
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(context.Background(), publishAcknowledgementTimeout)
	defer cancel()
	clocked := clockedFuture{PubAckFuture: future, ok: make(chan *nats.PubAck, 1), failed: make(chan error, 1)}
	ok, failed := future.Ok(), future.Err()
	go func() {
		select {
		case ack := <-ok:
			clocked.ok <- ack
		case err := <-failed:
			clocked.failed <- err
		case <-ctx.Done():
			select {
			case ack := <-ok:
				clocked.ok <- ack
			case err := <-failed:
				clocked.failed <- err
			default:
				clocked.failed <- nats.ErrAsyncPublishTimeout
			}
		}
	}()
	return acknowledged(clocked)
}

func (h *clientTestHooks) requestExpiryForTest(expiry <-chan struct{}, deadline time.Time) (<-chan struct{}, requestFlushHook) {
	if h.requestExpiry == nil {
		return expiry, requestFlushHook{}
	}
	replaced, settled := h.requestExpiry(deadline)
	if replaced == nil {
		replaced = expiry
	}
	return replaced, requestFlushHook{settled: settled}
}

type requestFlushHook struct{ settled func() }

func (h requestFlushHook) settledForTest() { calledForTest(h.settled) }

func (h *clientTestHooks) beforeCoreSendFlushForTest() { calledForTest(h.beforeCoreSendFlush) }

func (h *clientTestHooks) afterCoreSendFlushForTest() { calledForTest(h.afterCoreSendFlush) }

func (h *clientTestHooks) beforeDefiniteDialForTest(ctx context.Context) {
	if hook := h.beforeDefiniteDial.Load(); hook != nil {
		(*hook)()
	}
	if hook := h.definiteDialIn.Load(); hook != nil {
		(*hook)(ctx)
	}
}

func (h *clientTestHooks) definiteEndForTest(ctx context.Context) {
	if hook := h.definiteEnd.Load(); hook != nil {
		(*hook)(ctx)
	}
}

func (h *clientTestHooks) beforeDefiniteSelectForTest(ctx context.Context, answered func() bool) {
	if hook := h.definiteSelect.Load(); hook != nil {
		(*hook)(ctx, answered)
	}
}

func (h *clientTestHooks) beforeDefiniteSettleForTest(ctx context.Context) {
	if hook := h.definiteSettle.Load(); hook != nil {
		(*hook)(ctx)
	}
}

func (h *clientTestHooks) beforeDefiniteRefusedSelectForTest(ctx context.Context, queued func() bool) {
	if hook := h.definiteRefusedSelect.Load(); hook != nil {
		(*hook)(ctx, queued)
	}
}

func (h *clientTestHooks) definiteRefusedWakeForTest(woken refusedWake) {
	if hook := h.definiteRefusedWake.Load(); hook != nil {
		(*hook)(woken)
	}
}

func (h *clientTestHooks) beforeDefiniteFlushForTest(nc *nats.Conn) {
	if hook := h.definiteFlush.Load(); hook != nil {
		(*hook)(nc)
	}
}

func (h *clientTestHooks) beforeDefiniteStatusForTest(nc *nats.Conn) {
	if hook := h.definiteStatus.Load(); hook != nil {
		(*hook)(nc)
	}
}

func (h *clientTestHooks) openedDefiniteForTest(nc *nats.Conn) {
	if hook := h.definiteOpened.Load(); hook != nil {
		(*hook)(nc)
	}
}

func (h *clientTestHooks) closeDefiniteForTest(nc *nats.Conn) {
	if hook := h.definiteClose.Load(); hook != nil {
		(*hook)(nc)
	}
	nc.Close()
}

func (h *clientTestHooks) closedHookForTest() { calledForTest(h.closedHook) }

func (h *clientTestHooks) beforeSubjectsKeptForTest() { calledForTest(h.beforeSubjectsKept) }

func (h *clientTestHooks) forwardWaitBoundForTest(bounded context.Context) {
	if bound := h.forwardWaitBound.Load(); bound != nil {
		(*bound)(bounded)
	}
}

func (h *clientTestHooks) beforeForwardRepeatTakenForTest(queued func() bool) {
	if hook := h.forwardRepeatTake.Load(); hook != nil {
		(*hook)(queued)
	}
}

func (h *clientTestHooks) beforeStoredReadSelectForTest(ctx context.Context, answered func() bool) {
	if hook := h.storedReadSelect.Load(); hook != nil {
		(*hook)(ctx, answered)
	}
}

func (c *Client) afterPublishTransportForTest(topic string, jetStream bool) {
	if c != nil && c.afterPublishTransport != nil {
		c.afterPublishTransport(topic, jetStream)
	}
}

func (c *Client) replyWaitBeginsForTest() {
	if c == nil {
		return
	}
	if begins := c.replyWaitBegins.Load(); begins != nil {
		(*begins)()
	}
}

func (c *Client) beforeConfirmedPublishForTest(requestCtx context.Context) {
	if c == nil {
		return
	}
	if begins := c.beforeConfirmedPublish.Load(); begins != nil {
		(*begins)(requestCtx)
	}
}

func (c *Client) beforeArmForTest(subject string) {
	if c == nil {
		return
	}
	if before := c.beforeArm.Load(); before != nil {
		(*before)(subject)
	}
}

func (c *Client) afterConfirmFlushForTest(subject string) {
	if c == nil {
		return
	}
	if answered := c.confirmFlushAnswered.Load(); answered != nil {
		(*answered)(subject)
	}
}

// SubOKForTest reports whether the client's JetStream subscription, the registration Subscribe
// makes, is active on a live connection: the client holds a valid handle for it, on a connection
// that is not closed. It is for tests alone: no deployed program reads it, and no listener makes
// that registration, so a listener's client reports false. The tests of this package and of
// Dispatch's intakes, which make it, read it to see the subscription the client holds, which no
// other call shows.
func (c *Client) SubOKForTest() bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	return connOK && subscriptionOK(&c.streamSubscription)
}

// SubSubjectForTest is the subject the subscription this client holds on the JetStream transport
// delivers on, empty while the client is replacing it. A nats.Bind registration may name a filter
// subject, while the subscription nats.go returns carries the consumer's configured DeliverSubject:
// measured against a real server, sub.Subject equals info.Config.DeliverSubject for a nats.Bind
// push subscription. It is for tests alone: a test of Dispatch's Legion intake reads it beside
// SubOKForTest to see the subscription its client holds.
func (c *Client) SubSubjectForTest() string {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	active := c.streamSubscription.active
	if active == nil || !active.IsValid() {
		return ""
	}
	return active.Subject
}

// SubjectsRereadEnded is when the client's last read of the stream's subjects for a publish ended.
func (c *Client) SubjectsRereadEnded() time.Time {
	c.subjectsRereadMu.Lock()
	defer c.subjectsRereadMu.Unlock()
	return c.subjectsRereadAt
}

func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.afterInstall != nil {
		c.afterInstall(nc)
	}
}

func (c *Client) lifeEndGateForTest() {
	if c != nil && c.lifeEndGate != nil {
		c.lifeEndGate()
	}
}

func (h *clientTestHooks) beforeCoreSubscriptionForTest() {
	if before := h.beforeCoreSubscription.Load(); before != nil {
		(*before)()
	}
}

func (h *clientTestHooks) afterCoreSubscriptionForTest(sub *nats.Subscription) {
	if after := h.afterCoreSubscription.Load(); after != nil {
		(*after)(sub)
	}
}

type windowTestHooks struct {
	afterConnected        atomic.Pointer[func()]
	pinCountRead          atomic.Pointer[func()]
	connectionWaitEntered atomic.Pointer[func()]
	requestSubscribed     atomic.Pointer[func()]
	requestDeadlineSet    atomic.Pointer[func(deadline time.Time)]
	requestWaitBegins     atomic.Pointer[func(replies <-chan *nats.Msg)]
	sizeCheckAnswered     atomic.Pointer[func()]
	beforeRefusal         atomic.Pointer[func()]
	beforeRefusalEnqueue  atomic.Pointer[func()]
	acknowledgementWait   atomic.Pointer[func(future nats.PubAckFuture) nats.PubAckFuture]
	definiteAnswerSelect  atomic.Pointer[func(queued func() bool)]
}

func loadedForTest(hook *atomic.Pointer[func()]) {
	if set := hook.Load(); set != nil {
		(*set)()
	}
}

func (h *windowTestHooks) beforeConnectionWaitForTest() { loadedForTest(&h.connectionWaitEntered) }

func (h *windowTestHooks) afterConnectedForTest() { loadedForTest(&h.afterConnected) }

func (h *windowTestHooks) afterPinCountReadForTest() { loadedForTest(&h.pinCountRead) }

func (h *windowTestHooks) afterRequestSubscribedForTest() { loadedForTest(&h.requestSubscribed) }

func (h *windowTestHooks) afterRequestDeadlineSetForTest(deadline time.Time) {
	if set := h.requestDeadlineSet.Load(); set != nil {
		(*set)(deadline)
	}
}

func (h *windowTestHooks) beforeFirstRequestWaitForTest(replies <-chan *nats.Msg) {
	if begins := h.requestWaitBegins.Load(); begins != nil {
		(*begins)(replies)
	}
}

func (h *windowTestHooks) afterSizeCheckForTest() { loadedForTest(&h.sizeCheckAnswered) }

func (h *windowTestHooks) beforeRefusalForTest() { loadedForTest(&h.beforeRefusal) }

func (h *windowTestHooks) beforeRefusalEnqueueForTest() { loadedForTest(&h.beforeRefusalEnqueue) }

func (h *windowTestHooks) acknowledgementWaitForTest(future nats.PubAckFuture) nats.PubAckFuture {
	if wait := h.acknowledgementWait.Load(); wait != nil {
		return (*wait)(future)
	}
	return future
}

func (h *windowTestHooks) beforeDefiniteAnswerSelectForTest(queued func() bool) {
	if selecting := h.definiteAnswerSelect.Load(); selecting != nil {
		(*selecting)(queued)
	}
}

type lifeTestHooks struct {
	checkRead   atomic.Pointer[func()]
	reportTaken atomic.Pointer[func()]
	follows     uint64
}

func (h *lifeTestHooks) afterFollowedForTest() { h.follows++ }

func (h *lifeTestHooks) afterCheckReadForTest() { loadedForTest(&h.checkRead) }

func (h *lifeTestHooks) afterReportTakenForTest(status nats.Status) {
	if status != nats.CONNECTING && status != nats.CONNECTED {
		loadedForTest(&h.reportTaken)
	}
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
	return clientOption(func(o *connectOpts) { o.replyPath = hooks })
}

type replyPathTestHooks struct {
	hooks   ReplyPathHooks
	holding bool
	held    []replyEvent
}

func (h testHooks) ofReplyPath() replyPathTestHooks {
	return replyPathTestHooks{hooks: h.replyPath, holding: h.replyPath.RefusalsHeld != nil}
}

func (rp *ReplyPath) afterStartForTest() {
	if held := rp.hooks.RefusalsHeld; held != nil {
		rp.running.Go(func() { rp.releaseRefusals(held) })
	}
}

func (h *replyPathTestHooks) beforeProbeForTest() { calledForTest(h.hooks.ConfirmationStarts) }

func (h *replyPathTestHooks) aroundRefusalForTest(apply func(replyEvent) replyWork) func(replyEvent) replyWork {
	if !h.holding {
		return apply
	}
	return func(refusal replyEvent) replyWork {
		h.held = append(h.held, refusal)
		return replyIdle
	}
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

type sessionTestHooks struct {
	requeueHooks      requeueHooks
	createFault       func(consumer string) error
	updateFault       func(consumer string) error
	deleteAnswerFault func(consumer string) error
	deleteSendFault   func(consumer string) error
	infoFault         func(consumer string) error
	recordFault       func(sessionID string) error
	flushEnded        func(SessionPullFlushEnd)
	drainBegun        func()
	readWaiting       func()
	beforeNextPull    func(sessionID string)
	trailUntil        time.Time
	trailBy           uint64
}

func setForTest[T any](s *SessionConsumers, hook *T, to T) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	*hook = to
}

func readForTest[T any](s *SessionConsumers, hook *T) T {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return *hook
}

func (s *SessionConsumers) faultForTest(fault *func(string) error, name string) error {
	if set := readForTest(s, fault); set != nil {
		return set(name)
	}
	return nil
}

func (s *SessionConsumers) unlessFaultedForTest(fault *func(string) error, name string, call func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return func() (*jetstream.ConsumerInfo, error) {
		if err := s.faultForTest(fault, name); err != nil {
			return nil, err
		}
		return call()
	}
}

func (s *SessionConsumers) ForceReconnect() error { return s.client.Conn.ForceReconnect() }

func (s *SessionConsumers) CloseConnection() { s.client.Connection().Close() }

// HoldEarlierRefusalForTest publishes to subject on the consumers' connection, which the server must
// refuse, and holds the report of that refusal back from the client. deliver gives the report to the
// client and returns once the client has handled it; a second call returns the first call's answer.
func (s *SessionConsumers) HoldEarlierRefusalForTest(ctx context.Context, subject string) (deliver func() error, err error) {
	conn := s.client.Connection()
	handle, gate, handled := conn.ErrorHandler(), make(chan struct{}), make(chan error, 16)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		<-gate
		if handle != nil {
			handle(nc, sub, err)
		}
		select {
		case handled <- err:
		default:
		}
	})
	if err := conn.Publish(subject, nil); err != nil {
		return nil, err
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		return nil, err
	}
	if refused, ok := RefusedPublishSubject(conn.LastError()); !ok || refused != subject {
		return nil, fmt.Errorf("the connection's last error is %v, want the server's refusal of the publish to %s", conn.LastError(), subject)
	}
	return sync.OnceValue(func() error {
		close(gate)
		for {
			select {
			case err := <-handled:
				if refused, ok := RefusedPublishSubject(err); ok && refused == subject {
					return nil
				}
			case <-ctx.Done():
				return fmt.Errorf("the client did not handle the held refusal of %s: %w", subject, ctx.Err())
			}
		}
	}), nil
}

// BeforePublishForTest runs before as each send of the consumers' client begins, before its publish
// goes out: as a confirmed publish on the client's connection begins, once its send is open, and
// before the dial of a connection for a definite answer. After before, a confirmed publish waits up to
// a second for its send's context to end, so a send that the client ends for what before did ends
// before its publish goes out.
func (s *SessionConsumers) BeforePublishForTest(before func()) (restore func()) {
	hook := func(requestCtx context.Context) {
		before()
		select {
		case <-requestCtx.Done():
		case <-time.After(time.Second):
		}
	}
	s.client.beforeConfirmedPublish.Store(&hook)
	s.client.beforeDefiniteDial.Store(&before)
	return func() {
		s.client.beforeConfirmedPublish.Store(nil)
		s.client.beforeDefiniteDial.Store(nil)
	}
}

func (s *SessionConsumers) SetCreateFault(fault func(consumer string) error) {
	setForTest(s, &s.createFault, fault)
}

func (s *SessionConsumers) SetUpdateFault(fault func(consumer string) error) {
	setForTest(s, &s.updateFault, fault)
}

func (s *SessionConsumers) SetDeleteAnswerFault(fault func(consumer string) error) {
	setForTest(s, &s.deleteAnswerFault, fault)
}

func (s *SessionConsumers) SetDeleteSendFault(fault func(consumer string) error) {
	setForTest(s, &s.deleteSendFault, fault)
}

func (s *SessionConsumers) SetInfoFault(fault func(consumer string) error) {
	setForTest(s, &s.infoFault, fault)
}

func (s *SessionConsumers) SetFlushObserver(observe func(SessionPullFlushEnd)) {
	setForTest(s, &s.flushEnded, observe)
}

func (s *SessionConsumers) SetDrainObserver(observe func()) { setForTest(s, &s.drainBegun, observe) }

// SetReadObserver lets tests release a held reply handler after ReadDelivered queues its barrier.
func (s *SessionConsumers) SetReadObserver(observe func()) { setForTest(s, &s.readWaiting, observe) }

func (s *SessionConsumers) SetBeforeNextPull(hold func(sessionID string)) {
	setForTest(s, &s.beforeNextPull, hold)
}

func (s *SessionConsumers) SetRequeueHold(hold func(ctx context.Context) error) {
	setForTest(s, &s.requeueHooks.hold, hold)
}

func (s *SessionConsumers) SetRequeueFault(fault func() bool) {
	setForTest(s, &s.requeueHooks.fault, fault)
}

func (s *SessionConsumers) aroundCreateForTest(name string, send func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return s.unlessFaultedForTest(&s.createFault, name, send)
}

func (s *SessionConsumers) aroundUpdateForTest(name string, send func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return s.unlessFaultedForTest(&s.updateFault, name, send)
}

func (s *SessionConsumers) aroundInfoForTest(name string, read func() (*jetstream.ConsumerInfo, error)) func() (*jetstream.ConsumerInfo, error) {
	return s.unlessFaultedForTest(&s.infoFault, name, read)
}

func (s *SessionConsumers) aroundDeleteForTest(name string, send func() error) func() error {
	return func() error {
		if err := s.faultForTest(&s.deleteSendFault, name); err != nil {
			return err
		}
		if err := send(); err != nil {
			return err
		}
		return s.faultForTest(&s.deleteAnswerFault, name)
	}
}

func (s *SessionConsumers) aroundResumeRecordForTest(sessionID string, publish func() (StoredAck, error)) func() (StoredAck, error) {
	return func() (StoredAck, error) {
		if err := s.faultForTest(&s.recordFault, sessionID); err != nil {
			return StoredAck{}, err
		}
		return publish()
	}
}

func (s *SessionConsumers) afterBarrierQueuedForTest() { calledForTest(readForTest(s, &s.readWaiting)) }

func (s *SessionConsumers) afterStreamReadForTest(state sessionStreamState) sessionStreamState {
	s.streamMu.Lock()
	until, by := s.trailUntil, s.trailBy
	s.streamMu.Unlock()
	if until.IsZero() || !s.client.ownClock().Now().Before(until) {
		return state
	}
	state.lastSeq -= min(by, state.lastSeq)
	return state
}

type requeueHooks struct {
	fault func() bool
	hold  func(ctx context.Context) error
}

func (s *SessionConsumers) SetRecordFault(fault func(sessionID string) error) {
	setForTest(s, &s.recordFault, fault)
}

func (s *SessionConsumers) requeueHooksNow() requeueHooks { return readForTest(s, &s.requeueHooks) }

func (h requeueHooks) afterShortAckWait(short, own time.Duration) time.Duration {
	if h.fault != nil && h.fault() {
		return own
	}
	return short
}

func (h requeueHooks) afterShortUpdate(ctx context.Context, err error) error {
	if h.hold == nil || !errors.Is(err, jetstream.ErrConsumerDoesNotExist) {
		return err
	}
	return cmp.Or(h.hold(ctx), err)
}

func (h requeueHooks) aroundWait(ctx context.Context, wait func() error) func() error {
	if h.hold == nil {
		return wait
	}
	return func() error { return h.hold(ctx) }
}

// BeforeCoreSubscriptionForTest holds a core subscription before registration replaces its predecessor.
func (c *Client) BeforeCoreSubscriptionForTest(before func()) (restore func()) {
	previous := c.beforeCoreSubscription.Swap(&before)
	return func() { c.beforeCoreSubscription.Store(previous) }
}

// AfterCoreSubscriptionForTest holds a core subscription after binding and before SubscribeCore returns.
func (c *Client) AfterCoreSubscriptionForTest(after func(*nats.Subscription)) (restore func()) {
	previous := c.afterCoreSubscription.Swap(&after)
	return func() { c.afterCoreSubscription.Store(previous) }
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

func flushEndOf(caller context.Context, err error) SessionPullFlushEnd {
	switch {
	case err == nil:
		return SessionPullFlushAnswered
	case caller.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return SessionPullFlushEndedByCaller
	}
	return SessionPullFlushEndedOtherwise
}

type pullTestHooks struct {
	beforeWait     func()
	flushEnded     func(SessionPullFlushEnd)
	drainBegun     func()
	beforeNextPull func(sessionID string)
}

func (s *SessionConsumers) pullHooksForTest() pullTestHooks {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return pullTestHooks{flushEnded: s.flushEnded, drainBegun: s.drainBegun, beforeNextPull: s.beforeNextPull}
}

func (h *pullTestHooks) beforeWaitForTest() { calledForTest(h.beforeWait) }

func (h *pullTestHooks) afterFlushForTest(caller context.Context, err error) {
	if h.flushEnded != nil {
		h.flushEnded(flushEndOf(caller, err))
	}
}

func (h *pullTestHooks) afterDrainBegunForTest() { calledForTest(h.drainBegun) }

func (h *pullTestHooks) beforeNextPullForTest(sessionID string) {
	if h.beforeNextPull != nil {
		h.beforeNextPull(sessionID)
	}
}

var fixtureConns sync.Map

func fixtureConn(conn *nats.Conn) bool {
	_, marked := fixtureConns.Load(weak.Make(conn))
	return marked
}

func CreateCopiedBucketsOn(conn *nats.Conn) {
	key := weak.Make(conn)
	if _, marked := fixtureConns.LoadOrStore(key, struct{}{}); !marked {
		runtime.AddCleanup(conn, func(key weak.Pointer[nats.Conn]) { fixtureConns.Delete(key) }, key)
	}
}

// WithConnectedVersion supplies a test's stand-in for the connected server's version. A batch takes
// an error of read for a connection that reports no version.
func WithConnectedVersion(read func(context.Context, *nats.Conn) (string, error)) ConnectOption {
	return clientOption(func(o *connectOpts) {
		o.connectedVersion = read
		o.batchGateVersion = func(ctx context.Context, conn *nats.Conn) string {
			version, err := read(ctx, conn)
			if err != nil {
				return ""
			}
			return version
		}
	})
}
