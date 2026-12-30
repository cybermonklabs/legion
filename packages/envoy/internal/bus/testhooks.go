package bus

import (
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

var firstConnectGate atomic.Pointer[<-chan struct{}]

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

var severResetHook atomic.Pointer[func()]

func AfterSeverResetForTest(reset func()) (restore func()) {
	previous := severResetHook.Swap(&reset)
	return func() { severResetHook.Store(previous) }
}

type streamReadStep uint8

const (
	beforeStreamJS streamReadStep = iota
	beforeStreamAnswerWait
	beforeStreamAnswerSent
	streamAnswered
	afterStreamReport
	beforeConnectionChanged
	beforeConnected
)

var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

var heldStateReadBegins atomic.Pointer[func(conn *nats.Conn)]

func beforeHeldStateRead(conn *nats.Conn) {
	if begins := heldStateReadBegins.Load(); begins != nil {
		(*begins)(conn)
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
