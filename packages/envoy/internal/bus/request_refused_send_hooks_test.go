//go:build testhooks

package bus

import "testing"

// withBeforeRequestSend runs on a request's goroutine (requestConfirmed, RequestCore,
// RequestOnConnection, RequestOnConnectionWithoutWait). It runs after any default-policy
// connection wait (ensureConnWithContext) and after the connection watch is taken, before the
// send begins. RequestOnConnectionWithoutWait skips admission but retains the watch.
// Nothing outside a test sets it.
func withBeforeRequestSend(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.seams.beforeRequestSend = before })
}

// A request whose connection drops between its wait for the connection (ensureConnWithContext) and
// its send waits for the connection and goes out once it is back, in each of the three request
// forms (requestConfirmed, RequestCore, RequestOnConnection).
func TestARequestDroppedAfterItsWaitWaitsForTheConnectionAndSendsOnce(t *testing.T) {
	t.Parallel()
	testRequestRefusedBeforeSend(t, "dropped_after_its_wait", withBeforeRequestSend)
}
