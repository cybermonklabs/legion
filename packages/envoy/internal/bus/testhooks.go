//go:build testhooks

package bus

import (
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

// firstConnectGate holds the channel the first-connect callback of a client that connects in the
// background waits on, once it has recorded the connection's report for the connected flag
// (Client.noteConnection) and before it logs the connection and runs onConnect
// (connectInBackground). Only tests set it (HoldFirstConnectForTest); it is nil otherwise, and the
// callback waits for nothing.
var firstConnectGate atomic.Pointer[<-chan struct{}]

// awaitFirstConnectGate waits, in the first-connect callback (connectInBackground), until the gate
// HoldFirstConnectForTest installed is closed, and returns at once when none is installed. The
// production build's twin does nothing.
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

// severResetHook is called by Sever once it has reset every socket of the connection and before it
// closes the connection. Only tests set it (AfterSeverResetForTest); it is nil otherwise, and Sever
// calls nothing between the two.
var severResetHook atomic.Pointer[func()]

// afterSeverReset calls the hook AfterSeverResetForTest installed, if any: Sever calls it once it
// has reset every socket of the connection and before it closes the connection. The production
// build's twin does nothing.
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

// streamReadStepForTest runs streamReadStepHook, when a test has set it, at step of the stream
// read and the connection wait.
func (c *Client) streamReadStepForTest(step streamReadStep) {
	if hook := streamReadStepHook.Load(); hook != nil {
		(*hook)(c, step)
	}
}

// streamReadStepHook runs at the steps of the stream read and the connection wait (streamReadStep):
// before the stream read and the connection wait take a lock, so a test can end a live context at
// that step while holding the lock itself; and at the stream read's wait (streamReadWatch), before
// it reads its request's answer and its listener's report, before and once its request puts its
// answer where that wait reads it, and once the wait has taken a report, so a test can choose
// which of the two the wait takes first. Only tests set it.
var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

// clientTestHooks are a client's install and life-end hooks, each nil until a test sets it. The
// production build's twin is empty.
type clientTestHooks struct {
	// lifeEndGate runs right before a connection watch ends its request at the loss of its
	// connection (connWatch.bound), on the watch's goroutine. A test sets it (withLifeEndGate,
	// close_lost_testhooks_test.go) to hold that end until a request has had nats.go's answer for
	// its connection's close, the order nats.go gives when close clears the pending requests before
	// its status report.
	lifeEndGate func()
	// afterInstall runs once an install has set the connected flag and let go of mu
	// (afterInstallForTest). A test sets it to deliver a connection event in that moment.
	afterInstall func(*nats.Conn)
}

// afterInstallForTest runs the client's afterInstall test hook, when one is set, once an install
// has set the connected flag and let go of c.mu: the moment a connection event can land after the
// install. Nothing outside a test sets it.
func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.testHooks.afterInstall != nil {
		c.testHooks.afterInstall(nc)
	}
}

// lifeEndGateForTest runs the client's lifeEndGate test hook, when one is set, right before a
// watch ends its request at the loss of its connection (bound). Nothing outside a test sets it. A
// watch of a connection no client owns (RequestConfirmedOnConn) has a nil client, and runs none.
func (c *Client) lifeEndGateForTest() {
	if c != nil && c.testHooks.lifeEndGate != nil {
		c.testHooks.lifeEndGate()
	}
}
