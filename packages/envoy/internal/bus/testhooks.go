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

// clientSeams is a client's test seams: hooks a test sets on one client to act at a moment of its
// work. Only this build declares them; the production build's clientSeams is struct{}, so neither
// the state nor a setter of it is in that build.
type clientSeams struct {
	// afterInstall, when not nil, runs once an install has set the connected flag and let go of
	// mu (afterInstallForTest). A test sets it to deliver a connection event in that moment.
	afterInstall func(*nats.Conn)
	// watchWentOn, when not nil, runs on the goroutine of a connection watch (connWatch.lost,
	// connWatch.bound) each time a connection event it woke on left its request unlost, once it
	// has taken the channel it waits on next. A test sets it (WithWatchWentOn,
	// export_hooks_test.go) to land the reconnect that follows a disconnect there, the moment a
	// watch that took its next channel only after its read of the connection missed.
	watchWentOn func()
}

// afterInstallForTest runs the client's afterInstall test hook, when one is set, once an install
// has set the connected flag and let go of c.mu: the moment a connection event can land after the
// install. The production build's twin does nothing.
func (c *Client) afterInstallForTest(nc *nats.Conn) {
	if c.seams.afterInstall != nil {
		c.seams.afterInstall(nc)
	}
}

// watchWentOnForTest runs the client's watchWentOn test hook, when one is set, on a watch that
// has taken its next channel after an event that left its request unlost (lost, bound). The
// production build's twin does nothing.
func (c *Client) watchWentOnForTest() {
	if c.seams.watchWentOn != nil {
		c.seams.watchWentOn()
	}
}
