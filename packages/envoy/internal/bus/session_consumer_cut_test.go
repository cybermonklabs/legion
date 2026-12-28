package bus

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

const cutReconnectWait = 10 * time.Millisecond

func cutClients(t *testing.T, uri string, logger *slog.Logger, consumerOptions ...ConnectOption) (*Client, *SessionConsumers) {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1), WithReconnectWait(cutReconnectWait))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, logger, answered(t, append([]ConnectOption{WithReconnectWait(cutReconnectWait)}, consumerOptions...)...)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
}

func reconnectsBeforeCut(owner *Client, consumers *SessionConsumers) (uint64, uint64) {
	return owner.Conn.Stats().Reconnects, consumers.client.Conn.Stats().Reconnects
}

func awaitReconnectsAfterCut(t *testing.T, owner *Client, consumers *SessionConsumers, ownerBefore, consumersBefore uint64) {
	t.Helper()
	testwait.Until(t, "the stream's owner and the session consumers to reconnect after the cut", func() (string, bool) {
		ownerReading, ownerBack := connectedAgain(owner.Conn, ownerBefore+1)
		consumersReading, consumersBack := connectedAgain(consumers.client.Conn, consumersBefore+1)
		return fmt.Sprintf("owner: %s; consumers: %s", ownerReading, consumersReading), ownerBack && consumersBack
	})
}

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
