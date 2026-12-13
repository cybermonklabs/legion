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

// streamReadStepHook runs before the stream read and connection wait take a lock. Only tests set
// it so they can end a live context at that step while holding the lock themselves.
var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

// streamReadStepForTest runs the hook a test installed in streamReadStepHook, if any, at step of
// one of the bounded reads (StreamExists, AwaitConnected), before the read takes a lock. The
// production build's twin does nothing.
func streamReadStepForTest(c *Client, step streamReadStep) {
	if hook := streamReadStepHook.Load(); hook != nil {
		(*hook)(c, step)
	}
}

// clientSeams holds the hooks that the Client's ...ForTest methods run. The production build's
// clientSeams is struct{}.
type clientSeams struct {
	// beforeStoredSend runs after sendStored reads its first JetStream context (resend false),
	// and before its closed-connection retry waits for a connection (resend true).
	// Nothing outside a test sets it.
	beforeStoredSend func(resend bool)
	// beforeRequestSend runs on a request's goroutine (requestConfirmed, RequestCore,
	// RequestOnConnection, RequestOnConnectionWithoutWait) after any default-policy connection
	// wait and after the connection watch is taken, before the send begins.
	// RequestOnConnectionWithoutWait skips admission but retains the watch. A test sets it to drop
	// the connection in that window and check that, under the default policy, a refused send waits
	// for the connection and goes out once.
	beforeRequestSend func()
	// afterInstall, when not nil, runs once an install has set the connected flag and let go of
	// mu (afterInstallForTest). A test sets it to deliver a connection event in that moment.
	afterInstall func(*nats.Conn)
	// watchWentOn, when not nil, runs on the goroutine of a connection watch (connWatch.lost,
	// connWatch.bound) each time a connection event it woke on left its request unlost, once it
	// has taken the channel it waits on next. A test sets it (WithWatchWentOn,
	// export_hooks_test.go) to land the reconnect that follows a disconnect there, the moment a
	// watch that took its next channel only after its read of the connection missed.
	watchWentOn func()
	// afterPublishTransport, when not nil, runs once PublishTakesJetStream has decided a publish's
	// transport, with the topic and the decision, on the caller's goroutine. A test of a program
	// that connects through this package sets it (WithAfterPublishTransport) to land a read of the
	// deployed subjects between a caller's one decision and the send it makes on that decision
	// (PublishAckOn).
	afterPublishTransport func(topic string, jetStream bool)
	// beforeSubjectsKept, when not nil, runs once a read of the deployed stream's subjects has its
	// answer and before keepSubjects keeps it. A test sets it to hold a read there while a read
	// that started after it ends.
	beforeSubjectsKept func()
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

// afterPublishTransportForTest runs the client's afterPublishTransport test hook, when one is set,
// with the topic and the transport PublishTakesJetStream decided. The production build's twin does
// nothing.
func (c *Client) afterPublishTransportForTest(topic string, jetStream bool) {
	if c != nil && c.seams.afterPublishTransport != nil {
		c.seams.afterPublishTransport(topic, jetStream)
	}
}

// WithAfterPublishTransport runs after once PublishTakesJetStream has decided a publish's
// transport, with the topic and the decision, on the caller's goroutine, so a test can land a read
// of the deployed subjects between a caller's one decision and the send it makes on it
// (PublishAckOn), which nothing else lets it time. It is exported for the tests of the programs
// that connect through this package.
func WithAfterPublishTransport(after func(topic string, jetStream bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.seams.afterPublishTransport = after })
}

// beforeSubjectsKeptForTest runs the client's beforeSubjectsKept test hook, when one is set, once a
// read of the deployed stream's subjects has its answer and before keepSubjects keeps it. The
// production build's twin does nothing.
func (c *Client) beforeSubjectsKeptForTest() {
	if c.seams.beforeSubjectsKept != nil {
		c.seams.beforeSubjectsKept()
	}
}

// beforeStoredSendForTest runs the client's beforeStoredSend hook at the first send or the
// closed-connection retry. The production build's twin does nothing.
func (c *Client) beforeStoredSendForTest(resend bool) {
	if c.seams.beforeStoredSend != nil {
		c.seams.beforeStoredSend(resend)
	}
}

// beforeRequestSendForTest runs the client's beforeRequestSend hook once a request has its
// connection watch and before its send. The production build's twin does nothing.
func (c *Client) beforeRequestSendForTest() {
	if c.seams.beforeRequestSend != nil {
		c.seams.beforeRequestSend()
	}
}
