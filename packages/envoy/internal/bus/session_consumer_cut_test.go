package bus

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cutReconnectWait is nats.go's wait between two rounds of redials (WithReconnectWait) for the two
// clients of a cut, the stream's owner and the session consumers. It is short, so each client
// redials soon after CutStream starts the server again, where the bus's own second would hold the
// row up to a second past the restart. It is safe because no verdict reads how long the reconnect
// took: the row waits for the reconnect through awaitReconnectsAfterCut.
const cutReconnectWait = 10 * time.Millisecond

// cutClients connects the two clients of a cut to the server at uri, each redialling at
// cutReconnectWait: the stream's owner, on a stream of one replica, and then the session
// consumers, which write their lines to logger (nil for the client's own). Both are built through
// answered, so their JetStream requests wait to the test's give-up and not the bus's ten seconds.
// The test's cleanup closes both.
// Its consumers carry an ack wait past the test binary's deadline (pastTheDeadline): no delivery
// comes again on the ack wait while the test runs, so a row that holds a delivery unacked while it
// waits for a later one, or reads a delivery count, holds it out of reach on every machine. A row
// that needs another ack wait sets its own before its consumer is made.
func cutClients(t *testing.T, uri string, logger *slog.Logger) (*Client, *SessionConsumers) {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1), WithReconnectWait(cutReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, logger, answered(t, WithReconnectWait(cutReconnectWait))...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
}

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
// the counts read before CutStream, both report CONNECTED, and both flush without error. The
// flush check catches the case where the relay's late close of the old client socket triggers a
// second reconnect after the first one passed.
//
// Read Reconnects before Status. A reconnect attempt that dials the server but then fails raises
// Stats().Reconnects (nats.go v1.55.0 :3578) before processConnectInit fails and sets the status
// back to RECONNECTING (:3587). Read Status first, and a CONNECTED read from before that attempt
// can pair with the count the attempt raised, so the wait would pass on a connection that is
// still reconnecting. A reconnect that succeeds cannot be seen half done: it raises the count and
// sets CONNECTED under one hold of nc.mu, which Stats() and Status() each take. Reading the count
// first stops the stale pair, and so does the Flush that follows; each is enough on its own, and
// the test does both.
func awaitReconnectsAfterCut(t *testing.T, owner *Client, consumers *SessionConsumers, ownerBefore, consumersBefore uint64) {
	t.Helper()
	// Reuse one context across retries so they do not register a cleanup per flush.
	ctx := testnats.Context(t)
	testwait.Until(t, "the stream's owner and the session consumers to reconnect after the cut", func() (string, bool) {
		ownerReconnects := owner.Conn.Stats().Reconnects
		ownerStatus := owner.Conn.Status()
		consumersReconnects := consumers.client.Conn.Stats().Reconnects
		consumersStatus := consumers.client.Conn.Status()

		if ownerStatus != natsgo.CONNECTED || ownerReconnects <= ownerBefore {
			return fmt.Sprintf("owner: status %v, %d reconnect(s) above before; consumers: status %v, %d above before",
				ownerStatus, ownerReconnects-ownerBefore, consumersStatus, consumersReconnects-consumersBefore), false
		}
		if consumersStatus != natsgo.CONNECTED || consumersReconnects <= consumersBefore {
			return fmt.Sprintf("owner: status %v, %d reconnect(s) above before; consumers: status %v, %d above before",
				ownerStatus, ownerReconnects-ownerBefore, consumersStatus, consumersReconnects-consumersBefore), false
		}
		if err := owner.Conn.FlushWithContext(ctx); err != nil {
			return fmt.Sprintf("owner flush: %v", err), false
		}
		if err := consumers.client.Conn.FlushWithContext(ctx); err != nil {
			return fmt.Sprintf("consumers flush: %v", err), false
		}
		return fmt.Sprintf("owner: status %v, %d reconnect(s) above before; consumers: status %v, %d above before",
			ownerStatus, ownerReconnects-ownerBefore, consumersStatus, consumersReconnects-consumersBefore), true
	})
}
