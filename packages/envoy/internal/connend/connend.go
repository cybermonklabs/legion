// Package connend tells the holder of a NATS connection when the connection ends. Package
// nativeclient ends a session's link by it when the connection closes or reconnects, and package
// publish releases a connection's coordinator by it when the connection closes.
//
// It reads the connection's own status events (nats.Conn.StatusChanged), not its closed handler:
// an owner can replace that handler, and NoCallbacksAfterClientClose skips it on the owner's own
// Close, while nats.go sends CLOSED on every close (Conn.close) and RECONNECTING before every
// reconnect, ForceReconnect's included, which reconnects even with AllowReconnect off.
package connend

import "github.com/nats-io/nats.go"

// AtClose calls ended once, on a goroutine of its own, when conn closes.
func AtClose(conn *nats.Conn, ended func()) {
	watch(conn, ended, conn.IsClosed, nats.CLOSED)
}

// AtCloseOrReconnect calls ended once, on a goroutine of its own, when conn closes or starts to
// reconnect, whichever comes first. A connection that reconnected before the call, as one whose
// ConnectedCB forces a reconnect can, has ended already.
func AtCloseOrReconnect(conn *nats.Conn, ended func()) {
	watch(conn, ended, func() bool {
		return conn.IsClosed() || conn.IsReconnecting() || conn.Stats().Reconnects != 0
	}, nats.CLOSED, nats.RECONNECTING)
}

// watch calls ended once when conn's status becomes one of statuses, or at once when before
// reports that conn came to one of them before the listener was registered. The listener reads
// only its first event, which always finds its ten-event buffer empty, so nats.go never drops it.
func watch(conn *nats.Conn, ended func(), before func() bool, statuses ...nats.Status) {
	events := conn.StatusChanged(statuses...)
	go func() {
		<-events
		conn.RemoveStatusListener(events)
		ended()
	}()
	if before() {
		// RemoveStatusListener closes events, which ends the wait above.
		conn.RemoveStatusListener(events)
	}
}
