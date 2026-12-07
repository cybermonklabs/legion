package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// R14 of dispatch://INFRA-3589 at the relay socket (#4819): the socket publishes a session's
// receipt on the session's own NATS connection, whose user the auth service gives a life of a few
// seconds, so it reconnects at each end of that life. A receipt published while it reconnects is
// held in the connection's reconnect buffer and goes out once the connection is back, and the
// socket stays open. The row cuts the proxy in front of the connection, publishes the receipt
// while it reconnects, and restores the proxy: the owner's consumer acks the message, the socket
// stays open, and no line says the socket could not reach NATS. Control: the connection with no
// reconnect buffer (nats.ReconnectBufSize(-1) in edgeSessionConns.dial); the publish is refused,
// the socket closes 1013 nats_unavailable, and the row fails naming it.
func TestAReceiptARelaySocketPublishesWhileNATSReconnectsGoesOutOnceItIsBack(t *testing.T) {
	t.Parallel()
	const closed = "edge: the relay socket could not reach NATS; it is closed"
	rig := newRelaySocketRig(t, withSocketNATSProxy())
	const session = "ses_edge_receipt_reconnect"
	credential := rig.credential(t, relaySocketPerson)
	rig.register(t, credential, session, "epoch-1")
	client := rig.openWith(t, session, credential)
	client.subscribeOwn(session)
	_, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(5 * time.Second)
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want a msg", frame.raw)
	}

	conn := rig.sessionConn(t, credential, session)
	rig.proxy.Cut()
	waitFor(t, "the session's connection to start reconnecting", conn.IsReconnecting)
	client.pub(frame.Reply, relayReplyDone)
	client.stillOpen(time.Second, "a receipt published while the session's connection reconnects")
	rig.proxy.Restore()
	awaitAcked(t, rig.owner.consumers, session, seq)
	client.stillOpen(time.Second, "the receipt's connection back")

	for _, record := range warnLinesNaming(rig.logs.String(), session) {
		if message, _ := record["msg"].(string); message == closed {
			t.Errorf("the socket logged %q at step %v with error %v, want no such line: the receipt waits for the connection", closed, record["step"], record["error"])
		}
	}
}
