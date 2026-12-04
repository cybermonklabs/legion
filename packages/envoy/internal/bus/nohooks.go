//go:build !testhooks

package bus

import "github.com/nats-io/nats.go"

// awaitFirstConnectGate does nothing: the production build holds no first-connect callback
// (connectInBackground). The testhooks build's twin waits on HoldFirstConnectForTest's gate.
func awaitFirstConnectGate() {}

// afterSeverReset does nothing: the production build calls nothing between Sever's reset of the
// sockets and its close. The testhooks build's twin calls AfterSeverResetForTest's hook.
func afterSeverReset() {}

// clientSeams is empty: the production build runs none of afterInstall, watchWentOn,
// afterPublishTransport and beforeSubjectsKept. The testhooks build's twin holds those four hooks.
type clientSeams struct{}

// afterInstallForTest does nothing: the production build runs no hook after an install. The
// testhooks build's twin runs the client's afterInstall hook, which only a test sets.
func (*Client) afterInstallForTest(*nats.Conn) {}

// watchWentOnForTest does nothing: the production build runs no hook on a watch that goes on. The
// testhooks build's twin runs the client's watchWentOn hook, which only a test sets.
func (*Client) watchWentOnForTest() {}

// afterPublishTransportForTest does nothing: the production build tells no hook of a publish's
// transport. The testhooks build's twin runs the client's afterPublishTransport hook, which only a
// test sets (WithAfterPublishTransport).
func (*Client) afterPublishTransportForTest(string, bool) {}

// beforeSubjectsKeptForTest does nothing: the production build runs no hook before it keeps a read
// of the deployed stream's subjects. The testhooks build's twin runs the client's
// beforeSubjectsKept hook, which only a test sets.
func (*Client) beforeSubjectsKeptForTest() {}
