//go:build testhooks

package bus

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/nats-io/nats.go"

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

type testHooks struct {
	lifeEndGate         func()
	afterInstall        func(*nats.Conn)
	reconnectWaitTick   func()
	jetStreamWatchTaken func()
	watchRead           func(read func() connWatch) connWatch
	beforeStoredSend    func(resend bool)
	beforeRequestSend   func()
	beforeRequestFlush  func()
	beforeRequestWait   func(loss <-chan struct{})
	requestExpiry       func(deadline time.Time) (expired <-chan struct{}, flushSettled func())
	beforeCoreSendFlush func()
	afterCoreSendFlush  func()
	signalledRecordRead func(found error)
	closedHook          func()
	replyPath           ReplyPathHooks
}

func (h testHooks) ofClient() clientTestHooks {
	return clientTestHooks{testHooks: h}
}

type clientTestHooks struct {
	testHooks
	beforeSubjectsKept     func()
	replyWaitBegins        atomic.Pointer[func()]
	beforeConfirmedPublish atomic.Pointer[func(requestCtx context.Context)]
	beforeCoreSubscription atomic.Pointer[func()]
	afterCoreSubscription  atomic.Pointer[func(*nats.Subscription)]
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

func (h *clientTestHooks) signalledRecordReadForTest(found error) {
	if h.signalledRecordRead != nil {
		h.signalledRecordRead(found)
	}
}

func (h *clientTestHooks) closedHookForTest() { calledForTest(h.closedHook) }

func (h *clientTestHooks) beforeSubjectsKeptForTest() { calledForTest(h.beforeSubjectsKept) }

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
