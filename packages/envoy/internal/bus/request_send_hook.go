package bus

// WithBeforeRequestSend runs before on a request's goroutine (requestConfirmed, RequestCore,
// RequestOnConnection, RequestOnConnectionWithoutWait), after any default-policy connection wait
// (ensureConnWithContext) and after the connection watch is taken, before the send begins. No
// deployment sets it, and no caller outside a test may. It is exported, not kept in this package's
// export_test.go, because a test of another package needs it too: Dispatch's take-over
// (internal/dispatch/delivery) drops the connection in the moment between RequestOnConnection's
// read of the connection and its watch's read, which nothing outside the client reaches, to show
// that a kept durable's update made under its consumer lease then waits for no connection.
func WithBeforeRequestSend(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestSend = before })
}
