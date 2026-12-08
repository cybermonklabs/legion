//go:build natslive

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEdgeRelaySocketDeliversABacklogOfTheLargestFramesToAModestReader holds an edge-bound
// session's frames in flight to what its socket at the edge holds, in count and in bytes: a
// backlog of more frames near the hub's max_payload than the socket holds (40 of about 1 MiB,
// where it holds 16 MiB and 64 KiB) is delivered whole to a client that reads one frame every
// 50 ms, about 20 MiB a second, and answers each done, and its socket is never closed. The shared
// listener's relay sends at most its consumer's window (relayEdgeInFlight) at once, which the
// socket holds whole (relaySocketPendingMsgs, relaySocketPendingBytes), so the client's pace sets
// the relay's. The backlog is stored while no socket subscribes, and the session's next
// registration restarts the relay at the floor, as in
// TestARelaySocketOfAPromptClientTakesABacklogPastItsPendingLimits; the client reads ahead no frame
// past the one it took (startRelaySocketClientAhead), so the socket's writes wait on its reads.
// Control: the edge-bound session's consumer given bus.SessionConsumerMaxAckPending, 1024
// (sessionDelivery.maxAckPendingOf answering 0); the restart sends the whole backlog at once, the
// socket closes 1013 slow_consumer on it, and the row fails naming the close.
func TestEdgeRelaySocketDeliversABacklogOfTheLargestFramesToAModestReader(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const (
		session = "ses_edge_large_backlog"
		backlog = 40
		// pace is how long the client takes over each frame before it answers done.
		pace = 50 * time.Millisecond
	)
	// Each stored message is an envelope whose payload brings it to 8 KiB under the hub's 1 MiB
	// max_payload, which leaves the relay's headers room, so its frame is near the largest the
	// relay sends.
	padding := 1<<20 - 8<<10
	credential := rig.credential(t, relaySocketPerson)
	rig.register(t, credential, session, "epoch-1")
	subject := contracts.LegacyAgentSubject(session)
	stored := map[string]bool{}
	for range backlog {
		item := listenerTestEnvelope(subject, "relay-test-"+id.New())
		item.Payload = strings.Repeat("x", padding)
		if _, err := rig.owner.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store a frame near the largest on %s: %v", subject, err)
		}
		stored[item.EventID] = true
	}
	info, err := rig.owner.consumers.Info(testwait.Context(t), session)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", session, err)
	}
	window := info.Config.MaxAckPending

	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session), upgradeHeader(credential))
	if err != nil {
		t.Fatalf("open the relay socket of %s: %v (%s)\n%s", session, err, describeUpgrade(response), rig.logs.String())
	}
	client := startRelaySocketClientAhead(t, conn, 0)
	client.subscribeOwn(session)
	// The relay sent the first frames of its window to no socket, and the registration below
	// restarts it at the floor, which deletes the consumer holding them and creates it again.
	awaitAckState(t, rig.owner.consumers, session, min(backlog, window), 0)
	awaitSessionConsumerStored(t, rig.owner.harness.client.Conn, session)
	rig.register(t, credential, session, "epoch-2")

	seen := map[string]bool{}
	deadline := time.After(listenerWaitBound(t))
	for len(seen) < backlog {
		select {
		case frame := <-client.frames:
			if frame.Op != "msg" {
				t.Fatalf("the socket sent %s after %d of %d frames, want only msg frames", frame.raw, len(seen), backlog)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(frame.data(t), &item); err != nil || !stored[item.EventID] {
				t.Fatalf("the socket sent a frame of %d bytes (%v) that is none of the stored backlog", len(frame.data(t)), err)
			}
			seen[item.EventID] = true
			// The client's pace over the frame it took: the property's input, not a wait for an
			// event of the listeners'.
			time.Sleep(pace)
			client.pub(frame.Reply, relayReplyDone)
		case err := <-client.closed:
			t.Fatalf("the socket of a client reading a frame every %s closed after %d of %d frames near 1 MiB, with the consumer of %s holding %d frames in flight: %v\n%s",
				pace, len(seen), backlog, session, window, err, rig.logs.String())
		case <-deadline:
			t.Fatalf("the socket of a client reading a frame every %s was sent %d of %d frames near 1 MiB within the time this package gives a wait", pace, len(seen), backlog)
		}
	}
	client.stillOpen(time.Second, "after the backlog of frames near 1 MiB")
	if window > relaySocketPendingMsgs || window*relayFrameMaxBytes > relaySocketPendingBytes {
		t.Errorf("the consumer of %s holds %d frames in flight, which at %d bytes a frame is more than its socket holds (%d frames, %d bytes)",
			session, window, relayFrameMaxBytes, relaySocketPendingMsgs, relaySocketPendingBytes)
	}
}
