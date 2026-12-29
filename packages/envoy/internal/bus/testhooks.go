//go:build testhooks

package bus

import (
	"context"
	"sync/atomic"

	"github.com/nats-io/nats.go"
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

// SubOKForTest reports whether the client's JetStream subscription, the registration Subscribe
// makes, is active on a live connection: the client holds a valid handle for it, on a connection
// that is not closed. It is for tests alone: no deployed program reads it, and no listener makes
// that registration, so a listener's client reports false. The tests of this package and of
// Dispatch's intakes, which make it, read it to see the subscription the client holds, which no
// other call shows.
func (c *Client) SubOKForTest() bool {
	return c.subscriptionOK(jetStreamSubscription)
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
	active := c.subscriptions[jetStreamSubscription].active
	if active == nil || !active.IsValid() {
		return ""
	}
	return active.Subject
}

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

type clientTestHooks struct {
	lifeEndGate  func()
	afterInstall func(*nats.Conn)
}

func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.testHooks.afterInstall != nil {
		c.testHooks.afterInstall(nc)
	}
}

func (c *Client) lifeEndGateForTest() {
	if c != nil && c.testHooks.lifeEndGate != nil {
		c.testHooks.lifeEndGate()
	}
}

type requeueHooks struct {
	fault func() bool
	hold  func(ctx context.Context) error
}

func (s *SessionConsumers) SetRequeueHold(hold func(ctx context.Context) error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.hold = hold
}

func (s *SessionConsumers) SetRequeueFault(fault func() bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.requeueHooks.fault = fault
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
