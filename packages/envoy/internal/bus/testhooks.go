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
