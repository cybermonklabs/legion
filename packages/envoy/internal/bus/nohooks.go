//go:build !testhooks

package bus

// awaitFirstConnectGate does nothing: the production build holds no first-connect callback
// (connectInBackground). The testhooks build's twin waits on HoldFirstConnectForTest's gate.
func awaitFirstConnectGate() {}

// afterSeverReset does nothing: the production build calls nothing between Sever's reset of the
// sockets and its close. The testhooks build's twin calls AfterSeverResetForTest's hook.
func afterSeverReset() {}

// streamReadStepForTest does nothing: the production build runs no hook at the steps of the stream
// read and the connection wait. The testhooks build's twin runs streamReadStepHook.
func (*Client) streamReadStepForTest(streamReadStep) {}
