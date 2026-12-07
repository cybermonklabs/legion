package bus

import (
	"fmt"
	"sync/atomic"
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

// CorePendingLimitsForTest reads the pending limits of c's core subscription, each as messages
// then bytes: held, those of the subscription the client holds, and rebound, those of the same
// registration bound again on the client's connection (bind), as a restore binds it on a
// connection dialled to replace a closed one. It unsubscribes the subscription it bound before it
// returns. It is for tests alone: rolelane's test reads the role lane's limits through it.
func CorePendingLimitsForTest(c *Client) (held, rebound [2]int, err error) {
	c.subscriptionsMu.Lock()
	registration := c.subscriptions[coreSubscription]
	c.subscriptionsMu.Unlock()
	messages, bytes, err := registration.active.PendingLimits()
	if err != nil {
		return [2]int{}, [2]int{}, fmt.Errorf("bus: the core subscription's pending limits: %w", err)
	}
	held = [2]int{messages, bytes}
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	sub, err := bind(registration, conn, js)
	if err != nil {
		return [2]int{}, [2]int{}, fmt.Errorf("bus: bind the core registration again: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if messages, bytes, err = sub.PendingLimits(); err != nil {
		return [2]int{}, [2]int{}, fmt.Errorf("bus: the core registration bound again: pending limits: %w", err)
	}
	return held, [2]int{messages, bytes}, nil
}

// WithClosedHookForTest runs hook at the start of the client's handling of each close of a
// connection it dialled (onClosed), before the recovery the close starts, so a test can hold that
// work and catch a caller that returned before it ran. It is for tests alone, and for tests outside
// package bus: rooms' rebind test holds a close through it. The bus's own tests use WithClosedHook
// of export_test.go, as answered and bustest.Answered are the bus's copy and the one outside it.
func WithClosedHookForTest(hook func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.closedHook = hook })
}

// HookCoverageForTest reads the connection events and how many the successful hook runs covered.
// It is for tests alone: rooms' connection tests wait on it until the hooks cover an event.
func HookCoverageForTest(c *Client) (events, covered uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connEvents, c.hookedEvents
}
