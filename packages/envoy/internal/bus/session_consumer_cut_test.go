package bus

import (
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// reconnectsBeforeCut reads how many times each connection has reconnected so far. A test reads
// them before CutStream, then awaitReconnectsAfterCut waits until each count has risen and both
// connections are CONNECTED: that is the event CutStream causes, as the relay closes each client
// once its upstream ends, and nats.go reconnects through it. A wait on Connected() alone can
// pass on a connection that was connected before the Stop, before the client reads the relay's
// EOF: the publish that follows then meets the reconnect, and nats.go, whose reconnect buffer is
// off, answers 'outbound buffer limit exceeded'.
func reconnectsBeforeCut(owner *Client, consumers *SessionConsumers) (uint64, uint64) {
	return owner.Conn.Stats().Reconnects, consumers.client.Conn.Stats().Reconnects
}

// awaitReconnectsAfterCut waits until both connections have reconnected at least once more than
// the counts read before CutStream, both report CONNECTED, and both flush without error
// (connectedAgain, for each).
func awaitReconnectsAfterCut(t *testing.T, owner *Client, consumers *SessionConsumers, ownerBefore, consumersBefore uint64) {
	t.Helper()
	testwait.Until(t, "the stream's owner and the session consumers to reconnect after the cut", func() (string, bool) {
		ownerReading, ownerBack := connectedAgain(owner.Conn, ownerBefore+1)
		consumersReading, consumersBack := connectedAgain(consumers.client.Conn, consumersBefore+1)
		return fmt.Sprintf("owner: %s; consumers: %s", ownerReading, consumersReading), ownerBack && consumersBack
	})
}

// connectedAgain reads conn's reconnect count and then its status, and reports what it read and
// whether conn is connected again after a cut: the count has reached least, the status is
// CONNECTED, and a flush is answered. The flush check catches the case where the relay's late
// close of the old client socket triggers a second reconnect after the first one passed.
//
// Read Reconnects before Status. A reconnect attempt that dials the server but then fails raises
// Stats().Reconnects (nats.go v1.55.0 doReconnect) before processConnectInit fails and doReconnect
// sets the status back to RECONNECTING. Read Status first, and a CONNECTED read from before that
// attempt can pair with the count the attempt raised, so the wait would pass on a connection that
// is still reconnecting. A reconnect that succeeds cannot be seen half done: it raises the count
// and sets CONNECTED under one hold of nc.mu, which Stats() and Status() each take. Reading the
// count first stops the stale pair, and so does the Flush that follows; each is enough on its own,
// and the check does both.
func connectedAgain(conn *natsgo.Conn, least uint64) (string, bool) {
	reconnects := conn.Stats().Reconnects
	status := conn.Status()
	reading := fmt.Sprintf("status %v, %d reconnect(s) where it waits for %d", status, reconnects, least)
	if status != natsgo.CONNECTED || reconnects < least {
		return reading, false
	}
	if err := conn.Flush(); err != nil {
		return fmt.Sprintf("%s, flush: %v", reading, err), false
	}
	return reading, true
}
