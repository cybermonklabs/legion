package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// The helpers of late_watch_test.go's rows that read what only the loss epoch's code has: whether
// something follows a connection (followedConnLife), a connection's loss epoch (captureOf), and the
// terminal worker of a generic watched call (terminalWorkerBegins, which no code before the loss
// epoch runs).

// lateFollowed reports whether something follows conn (followedConnLife), reading connLives alone.
func lateFollowed(conn *nats.Conn) bool {
	return followedConnLife(conn) != nil
}

// lateEpochOf is conn's loss epoch now (captureOf). A connection the bus did not dial has none,
// which fails the row: its check of the epoch would read nothing.
func lateEpochOf(t *testing.T, conn *nats.Conn) <-chan struct{} {
	t.Helper()
	epoch, counted := captureOf(conn)
	if !counted {
		t.Fatal("precondition: the bus did not dial the connection, so it has no loss epoch for the row to read")
	}
	return epoch
}

// lateHoldTerminalWorker holds the terminal worker of each generic watched call of client
// (earlyWatchOf, terminalWorkerBegins) before it follows the connection, until the row opens the
// gate it returns. The test's end opens it, and takes the seam away, before the client closes.
func lateHoldTerminalWorker(t *testing.T, client *Client) *lateGate {
	t.Helper()
	gate := newLateGate()
	begins := gate.pass
	client.terminalWorkerBegins.Store(&begins)
	t.Cleanup(func() {
		client.terminalWorkerBegins.Store(nil)
		gate.open()
	})
	return gate
}
