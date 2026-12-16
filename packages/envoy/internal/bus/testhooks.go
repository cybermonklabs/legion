package bus

import (
	"context"
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

// firstConnectGate holds the channel the first-connect callback of a client that connects in the
// background waits on, once it has recorded the connection's report for the connected flag
// (Client.noteConnection) and before it logs the connection and runs onConnect
// (connectInBackground). Only tests set it (HoldFirstConnectForTest); it is nil otherwise, and the
// callback waits for nothing.
var firstConnectGate atomic.Pointer[<-chan struct{}]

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

// streamReadStepHook runs at the steps of the stream read and the connection wait (streamReadStep):
// before the stream read and the connection wait take a lock, so a test can end a live context at
// that step while holding the lock itself; and at the stream read's wait (streamReadWatch), before
// it reads its request's answer and its listener's report, before and once its request puts its
// answer where that wait reads it, and once the wait has taken a report, so a test can choose
// which of the two the wait takes first. Only tests set it.
var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

// closeAnswerWaitBegins, when set, runs in a generic watched call's wait (boundedBeside) when the
// call answered nats.go's close before the call's watch was taken, right before the wait for that
// watch begins, with the call's ctx. Only tests set it; it is nil otherwise. Every boundedBeside of
// the process runs it, so a row marks its own call's ctx and acts on that call alone.
var closeAnswerWaitBegins atomic.Pointer[func(ctx context.Context)]

// besideWatchBeginsForTest runs c's besideWatchBegins seam, when c is a client and the seam is
// set; it does nothing otherwise.
func (c *Client) besideWatchBeginsForTest() {
	if c == nil {
		return
	}
	if begins := c.besideWatchBegins.Load(); begins != nil {
		(*begins)()
	}
}

// besideWatchReadForTest runs c's besideWatchRead seam with down, when the seam is set.
func (c *Client) besideWatchReadForTest(down bool) {
	if read := c.besideWatchRead.Load(); read != nil {
		(*read)(down)
	}
}

// downReadTakenForTest runs c's downReadTaken seam with down, when the seam is set.
func (c *Client) downReadTakenForTest(down bool) {
	if taken := c.downReadTaken.Load(); taken != nil {
		(*taken)(down)
	}
}

// terminalWorkerBeginsForTest runs c's terminalWorkerBegins seam, when c is a client and the seam
// is set.
func (c *Client) terminalWorkerBeginsForTest() {
	if c == nil {
		return
	}
	if begins := c.terminalWorkerBegins.Load(); begins != nil {
		(*begins)()
	}
}

// answerWaitBeginsForTest runs c's answerWaitBegins seam with requestCtx, when the seam is set.
func (c *Client) answerWaitBeginsForTest(requestCtx context.Context) {
	if begins := c.answerWaitBegins.Load(); begins != nil {
		(*begins)(requestCtx)
	}
}

// closeAnswerWaitBeginsForTest runs the closeAnswerWaitBegins seam with ctx, when it is set.
func closeAnswerWaitBeginsForTest(ctx context.Context) {
	if begins := closeAnswerWaitBegins.Load(); begins != nil {
		(*begins)(ctx)
	}
}

// heldStateReadBegins, when set, runs on the caller's goroutine right before a read of nats.go's
// state that a call whose caller holds a lock across it (lockHeld) gives ConnLockWait
// (readHeldWithin), where the read follows a wait that has just read the connection up:
// UpdateExistingConsumer's read of the server's version, after connForRequest, and
// RequestConfirmedMsgOnConn's watch of its connection, after awaitConnectedFor. conn is the
// connection the read is of. Only tests set it, to take nats.go's connection lock at that moment:
// taken any earlier, the wait before the read would read the connection down and answer first. It
// is nil otherwise, and the read waits for nothing more (beforeHeldStateRead).
var heldStateReadBegins atomic.Pointer[func(conn *nats.Conn)]

// beforeHeldStateRead runs heldStateReadBegins on conn when a test has set it.
func beforeHeldStateRead(conn *nats.Conn) {
	if begins := heldStateReadBegins.Load(); begins != nil {
		(*begins)(conn)
	}
}
