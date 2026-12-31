//go:build testhooks

package bus

import (
	"cmp"
	"context"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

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
	lifeEndGate           func()
	afterInstall          func(*nats.Conn)
	beforeFailedRelease   func()
	reconnectWaitTick     func()
	jetStreamWatchTaken   func()
	watchRead             func(read func() connWatch) connWatch
	beforeStoredSend      func(resend bool)
	beforeRequestSend     func()
	beforeRequestFlush    func()
	beforeRequestWait     func(loss <-chan struct{})
	requestExpiry         func(deadline time.Time) (expired <-chan time.Time, flushSettled func())
	beforeCoreSendFlush   func()
	afterCoreSendFlush    func()
	signalledRecordRead   func(found error)
	closedHook            func()
	afterPublishTransport func(topic string, jetStream bool)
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

// WithAfterPublishTransport calls after with each topic's transport once a publish has chosen it.
func WithAfterPublishTransport(after func(topic string, jetStream bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.afterPublishTransport = after })
}

func calledForTest(hook func()) {
	if hook != nil {
		hook()
	}
}

func (h *clientTestHooks) reconnectWaitTickForTest(connection <-chan struct{}) (changed bool) {
	if h.reconnectWaitTick == nil {
		return false
	}
	h.reconnectWaitTick()
	select {
	case <-connection:
		return true
	default:
		return false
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

func (h *clientTestHooks) requestExpiryForTest(deadline time.Time, expired <-chan time.Time) (<-chan time.Time, requestFlushHook) {
	if h.requestExpiry == nil {
		return expired, requestFlushHook{}
	}
	replaced, settled := h.requestExpiry(deadline)
	return cmp.Or(replaced, expired), requestFlushHook{settled: settled}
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

func (c *Client) beforeFailedReleaseForTest() {
	if c.beforeFailedRelease != nil {
		c.beforeFailedRelease()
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

type requeueHooks struct {
	fault func() bool
	hold  func(ctx context.Context) error
	keep  func(ctx context.Context) error
	reads func(info *jetstream.ConsumerInfo)
}

func (s *SessionConsumers) SetRequeueHold(hold func(ctx context.Context) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.hold = hold
}

func (s *SessionConsumers) SetKeepHold(keep func(ctx context.Context) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.keep = keep
}

func (s *SessionConsumers) SetRequeueFault(fault func() bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.fault = fault
}

func (s *SessionConsumers) SetRestartRead(reads func(info *jetstream.ConsumerInfo)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.reads = reads
}

func (s *SessionConsumers) requeueHooksNow() requeueHooks {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return s.requeueHooks
}

func (h requeueHooks) faulted() bool { return h.fault != nil && h.fault() }

func (h requeueHooks) held(ctx context.Context) (held bool, err error) {
	if h.hold == nil {
		return false, nil
	}
	return true, h.hold(ctx)
}

func (h requeueHooks) kept(ctx context.Context) error {
	if h.keep == nil {
		return nil
	}
	return h.keep(ctx)
}

func (h requeueHooks) read(info *jetstream.ConsumerInfo) {
	if h.reads != nil {
		h.reads(info)
	}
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
