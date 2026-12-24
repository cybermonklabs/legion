//go:build testhooks

package bus

import (
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

var firstConnectGate atomic.Pointer[<-chan struct{}]

func awaitFirstConnectGate() {
	if gate := firstConnectGate.Load(); gate != nil {
		<-*gate
	}
}

// HoldFirstConnectForTest makes the first-connect callback of every client that connects in the
// background from here on wait until gate is closed, until the function it answers puts the gate
// it found back. It is for tests alone: it holds the moment nats.go reports the connection
// CONNECTED, which the client's connected flag takes, and the moment the client hears of it
// (onConnect) apart, so a test can land that callback inside work it chooses.
func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	previous := firstConnectGate.Swap(&gate)
	return func() { firstConnectGate.Store(previous) }
}

// AwaitingConnectionForTest reports whether c connects in the background and has yet to run its
// first-connect callback (onConnect). It is for tests alone, which read it beside
// HoldFirstConnectForTest.
func (c *Client) AwaitingConnectionForTest() bool { return c.awaitingFirstConnection() }

var severResetHook atomic.Pointer[func()]

func afterSeverReset() {
	if reset := severResetHook.Load(); reset != nil {
		(*reset)()
	}
}

// AfterSeverResetForTest makes every Sever from here on call reset once it has reset every socket
// of the connection (severableDialer.sever) and before it closes the connection, until the
// function it answers puts the hook it found back. reset runs on the caller of Sever, so it must
// not wait. It is for tests alone: a test that holds nats.go's connection lock itself, so the close
// that follows the reset waits for that lock and no state of the connection can be read without
// it, reads the hook as the one fact that the sever has reset the sockets.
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
