// The hooks and reads of a client for the tests that moved out of package bus to rolelane and
// rooms. Each is exported and has ForTest in its name, as those of testhooks.go are: a test of
// another package cannot reach export_test.go. They are for tests alone.

package bus

import "fmt"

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
