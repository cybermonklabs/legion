//go:build !testhooks

package bus

import "github.com/nats-io/nats.go"

// awaitFirstConnectGate does nothing: the production build holds no first-connect callback
// (connectInBackground). The testhooks build's twin waits on HoldFirstConnectForTest's gate.
func awaitFirstConnectGate() {}

// afterSeverReset does nothing: the production build calls nothing between Sever's reset of the
// sockets and its close. The testhooks build's twin calls AfterSeverResetForTest's hook.
func afterSeverReset() {}

// streamReadStepForTest does nothing: the production build runs no hook at the steps of the stream
// read and the connection wait. The testhooks build's twin runs streamReadStepHook.
func (*Client) streamReadStepForTest(streamReadStep) {}

// clientTestHooks is empty: the production build holds no install or life-end hook. The testhooks
// build's twin holds the two a test sets.
type clientTestHooks struct{}

// afterInstallForTest does nothing: the production build runs no hook once an install has set the
// connected flag. The testhooks build's twin runs the client's afterInstall hook.
func (*Client) afterInstallForTest(*nats.Conn) {}

// lifeEndGateForTest does nothing: the production build runs no hook before a watch ends its
// request at the loss of its connection. The testhooks build's twin runs the client's lifeEndGate.
func (*Client) lifeEndGateForTest() {}
