package bus

import "sync/atomic"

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

// reconnectReportHook runs at the top of each client's reconnect callback (Client.queueReconnect),
// on the connection's callback goroutine, once nats.go has reported the connection up and the
// client has set its connected flag, and before the client wakes a caller waiting on the event.
// Only tests set it (OnReconnectReportForTest); it is nil otherwise, and the callback calls
// nothing.
var reconnectReportHook atomic.Pointer[func(*Client)]

// OnReconnectReportForTest makes the reconnect callback of every client from here on call report
// with that client, in the callback itself, until the function it answers puts the hook it found
// back. The callback also reports a connection a client made in the background for the first
// time. report runs on the connection's callback goroutine, so it must not wait. It is for tests
// alone: a row that times a client's report of its reconnect takes the time where the report is
// made, and not on a goroutine the report wakes, whose start a loaded machine delays.
func OnReconnectReportForTest(report func(*Client)) (restore func()) {
	previous := reconnectReportHook.Swap(&report)
	return func() { reconnectReportHook.Store(previous) }
}

// reconnectReportedForTest runs reconnectReportHook for c, when a test has set it.
func (c *Client) reconnectReportedForTest() {
	if hook := reconnectReportHook.Load(); hook != nil {
		(*hook)(c)
	}
}

// requestReadUpHook runs in a request's wait for its connection (connForRequest) once that wait
// has read the connection up for a caller that holds something across the request, and before the
// request is sent. Only tests set it (AfterRequestReadUpForTest); it is nil otherwise, and the wait
// calls nothing.
var requestReadUpHook atomic.Pointer[func(*Client)]

// AfterRequestReadUpForTest makes every such request of every client from here on call readUp
// with that client once it has read the connection up and before it sends, on the caller's
// goroutine, until the function it answers puts the hook it found back. It is for tests alone: a
// row that drops the connection in readUp makes nats.go refuse the send that follows, as it refuses
// a send the connection dropped under just after that read, which no wait for a fact outside the
// bus can place.
func AfterRequestReadUpForTest(readUp func(*Client)) (restore func()) {
	previous := requestReadUpHook.Swap(&readUp)
	return func() { requestReadUpHook.Store(previous) }
}

// requestReadUpForTest runs requestReadUpHook for c, when a test has set it.
func (c *Client) requestReadUpForTest() {
	if hook := requestReadUpHook.Load(); hook != nil {
		(*hook)(c)
	}
}

// WithLifeEndGateForTest has the client run gate right before each of its connection watches ends
// its request at the loss of the connection (connWatch.bound), on the watch's goroutine. It is for
// tests alone: a row holds that end until the request has had nats.go's own answer, so the answer
// and not the loss is what the request's caller reads.
func WithLifeEndGateForTest(gate func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.lifeEndGate = gate })
}

// WithBeforeRequestSend runs before on a request's goroutine (requestConfirmed, RequestCore,
// RequestOnConnection, RequestOnConnectionWithoutWait), after any default-policy connection wait
// (ensureConnWithContext) and after the connection watch is taken, before the send begins. It is
// for tests alone; it is exported because a test of another package needs it too: Dispatch's
// take-over (internal/dispatch/delivery) drops the connection in the moment between
// RequestOnConnection's read of the connection and its watch's read, which nothing outside the
// client reaches, to show that a kept durable's update made under its consumer lease then waits
// for no connection.
func WithBeforeRequestSend(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestSend = before })
}
