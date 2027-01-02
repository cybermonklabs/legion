package main

import (
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReceiptARelaySocketPublishesWhileNATSReconnectsFailsByName(t *testing.T) {
	t.Parallel()
	const closed = "listener: the relay socket could not reach NATS; it is closed"
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withSocketNATSProxy(), withFlushWait(testwait.PastTheRun), withCloseGrace(testwait.PastTheRun), withOwnerReceiptWait(testwait.PastTheRun), withOwnerAckWait(testwait.PastTheRun))
	const session = "ses_edge_receipt_reconnect"
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	if wait := rig.owner.sessionConsumer(t, session).Config.AckWait; wait != testwait.PastTheRun {
		t.Fatalf("the delivery consumer's AckWait is %s, want %s", wait, testwait.PastTheRun)
	}
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(testwait.UntilGiveUp(t))
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want a msg", frame.raw)
	}

	rig.proxy.Cut()
	waitFor(t, "the socket replica's connection to start reconnecting", rig.client.Connection().IsReconnecting)
	client.pub(frame.Reply, bus.RelayReplyDone)
	if code, reason := client.closeCode(testwait.UntilGiveUp(t)); code != websocket.CloseTryAgainLater || reason != relaySocketReasonNATSUnavailable {
		t.Fatalf("the socket closed %d %q, want %d %q", code, reason, websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
	}

	written := 0
	for _, record := range warnLinesNaming(rig.logs.String(), session) {
		if message, _ := record["msg"].(string); message != closed {
			continue
		}
		written++
		failure, _ := record["error"].(string)
		if record["step"] != "publish a receipt" || !strings.Contains(failure, reconnectingReason) || strings.Contains(failure, reconnectBufferRefusal) {
			t.Errorf("the socket logged %q at step %v with error %q, want step %q naming %q and not %q", closed, record["step"], failure, "publish a receipt", reconnectingReason, reconnectBufferRefusal)
		}
	}
	if written != 1 {
		t.Errorf("the socket logged %q %d times, want once\n%s", closed, written, rig.logs.String())
	}
}
