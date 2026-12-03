//go:build !testhooks

package bus

import "github.com/nats-io/nats.go"

// awaitFirstConnectGate does nothing: the production build holds no first-connect callback
// (connectInBackground). The testhooks build's twin waits on HoldFirstConnectForTest's gate.
func awaitFirstConnectGate() {}

// afterSeverReset does nothing: the production build calls nothing between Sever's reset of the
// sockets and its close. The testhooks build's twin calls AfterSeverResetForTest's hook.
func afterSeverReset() {}

// clientSeams holds no state: the production build has no test seam on a client. The testhooks
// build's twin holds the afterInstall and watchWentOn hooks.
type clientSeams struct{}

// afterInstallForTest does nothing: the production build runs no hook after an install. The
// testhooks build's twin runs the client's afterInstall hook, which only a test sets.
func (*Client) afterInstallForTest(*nats.Conn) {}

// watchWentOnForTest does nothing: the production build runs no hook on a watch that goes on. The
// testhooks build's twin runs the client's watchWentOn hook, which only a test sets.
func (*Client) watchWentOnForTest() {}
