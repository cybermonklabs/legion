package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An edge relay socket's check of a frame that claims to be a too-large notice
// (relaySocket.noticeVerdict) makes two reads: the message the frame's headers name (readStoredAt,
// bus.Client.NextStoredMessage) and the stream's identity (bus.Client.StreamID). A read whose reply
// the drop of the socket replica's connection lost answers that loss
// (bus.ErrRequestLostWithConnection), and the socket holds the notice (withheldNoticeUnread): it
// forwards nothing of it, logs the held notice naming the loss, and leaves the message
// unacknowledged. The nak the hold answers cannot go out while NATS reconnects, since the replica's
// connection keeps no reconnect buffer, so the relay that sent the notice sends it again: once the
// notice's receipt wait has passed and the pause after it, the relay's probe sends the frame it held
// (rememberProbe, probeNATS), and the socket, whose connection is back, reads again and forwards
// it. The client gets the probe's frame, delivery 1, which it answers done alone, and nothing of
// the message after it. A probe's first answer ends the probe (onReply, probeNATS), and only a
// done is acknowledged before the restart at the ack floor (settleProbeBeforeRewind): a received
// ahead of the done, which the socket flushes before it reads the done (relaySocket.publish), would
// start that restart first, and the restart would send the message again, a repeat at-least-once
// delivery allows.
//
// The hold (testnats.ReplyHold) withholds the reply of the read on its prefix, then cuts the
// replica's connection and refuses its reconnects until the row has seen the notice held. The
// check's bound runs on a fake nothing moves before the give-up (relaySockets.checkClock,
// heldToTheGiveUp), so the read ends at the loss however long the box takes from the hold's report
// to the cut, and the held line names the loss, never that bound. The relay runs on the rig's fake
// clock (noticeIsolationRig.relayClock), which the row moves past the receipt wait and the pause.
// The replica reads the stream's subjects (STREAM.INFO) once an hour at most, so the identity
// row's hold takes the notice's read alone. The relay sends the probe's acknowledgement without
// waiting for the server, and the server processes acknowledgements on a queue of their own, out
// of order with the read of the consumer that has the restart keep it or reset it to its ack floor
// (bus.SessionConsumers.RestartAtFloor). That read waits for a restart turn
// (sessionRelays.restarts), so the row holds every turn from before its done until the consumer
// reports the message acknowledged.
//
// Controls: noticeVerdict forwarding a frame whose read failed, in place of its hold, fails the row
// at "the socket forwarded the notice whose", while its connection was down; the relay's probe
// sending nothing (probeNATS's sendFrame) fails it at the give-up of its wait for "the relay's
// probe to send the socket the notice of the message at"; settleProbeBeforeRewind leaving the
// probe's done unacknowledged fails it at the give-up of its wait for the consumer to acknowledge
// the message, where that wait's last read of the consumer ends ("read the consumer of").
func TestARelaySocketsNoticeReadTheDropLostHoldsTheNoticeUntilTheRelaySendsItAgain(t *testing.T) {
	t.Parallel()
	const (
		heldLine     = "listener: the relay socket held a notice"
		refusedLine  = "listener: the relay socket could not answer a frame it withheld"
		verifiedLine = "listener: the relay socket verifies its session's notices"
	)
	for _, row := range []struct {
		name, prefix string
		// cause is what the held notice's error names besides the loss.
		cause string
	}{
		{"the stored message's read (readStoredAt)", "$JS.API.STREAM.MSG.GET." + bus.Stream, "read sequence "},
		{"the stream identity's read (Client.StreamID)", "$JS.API.STREAM.INFO." + bus.Stream, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			rig := newNoticeIsolationRigVia(t, 16<<10, false, hold.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
			rig.socket.sockets.checkClock = heldToTheGiveUp(t)
			const session = "ses_notice_read_lost"
			agent := contracts.LegacyAgentSubject(session)
			client := rig.open(t, session, "PRIV")
			rig.register(t, session)

			withheld := hold.Hold(row.prefix)
			item, data, seq := rig.store(t, agent, listenerTestEnvelope(agent, "notice-read-lost-"+id.New()))
			testwait.Receive(t, "the hold to withhold the reply of the socket's "+row.name, withheld.Withheld())
			hold.Cut()
			t.Cleanup(hold.Restore)
			forwarded := testwait.Until(t, "the socket to hold the notice whose "+row.name+" the drop lost, or to forward it", func() (bool, bool) {
				sent := len(client.frames) > 0
				return sent, sent || len(edgeSessionLogLines(rig.socket.logs.String(), "WARN", heldLine, session)) > 0
			})
			if forwarded {
				t.Fatalf("the socket forwarded the notice whose %s the drop lost, while its connection was down: %.300s", row.name, client.next(0).raw)
			}
			lines := edgeSessionLogLines(rig.socket.logs.String(), "WARN", heldLine, session)
			cause, _ := lines[0]["error"].(string)
			if len(lines) != 1 || lines[0]["reason"] != withheldNoticeUnread || lines[0]["answer"] != relayReplyNak ||
				!strings.Contains(cause, bus.ErrRequestLostWithConnection.Error()) || !strings.Contains(cause, row.cause) {
				t.Fatalf("the socket logged %v for the notice, want one hold under %s answered %s whose error names the loss of %s (%v)",
					lines, withheldNoticeUnread, relayReplyNak, row.name, bus.ErrRequestLostWithConnection)
			}
			testwait.Until(t, "the socket to log the nak it could not send while NATS reconnected", func() (int, bool) {
				refused := len(edgeSessionLogLines(rig.socket.logs.String(), "WARN", refusedLine, session))
				return refused, refused > 0
			})
			if floor := ackFloorOf(t, rig.owner.consumers, session); floor >= seq {
				t.Fatalf("while the socket held the notice the consumer has everything through %d acknowledged, want the message at %d unacknowledged", floor, seq)
			}

			hold.Restore()
			testwait.Until(t, "the socket replica's connection to be back", func() (bool, bool) {
				back := rig.socket.client.Connected()
				return back, back
			})
			if err := rig.socket.client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the socket replica's connection once it was back: %v", err)
			}
			expireReceiptWait(t, rig.relayClock)
			backoff := rig.relayClock.Now().Add(relayPauseFirst)
			rig.relayClock.AwaitArmedAt(t, "the relay's pause once the notice's receipt wait passed", backoff)
			rig.relayClock.Set(backoff)
			frame := testwait.Receive(t, fmt.Sprintf("the relay's probe to send the socket the notice of the message at %d, once the connection was back", seq), client.frames)
			rig.requireNotice(t, frame, agent, item, data, seq, "")
			if delivered := frame.Headers[bus.RelayHeaderDelivered]; len(delivered) != 1 || delivered[0] != "1" {
				t.Errorf("the notice the socket forwarded carries %s %v, want 1: the relay's probe sends the frame it holds, where a nak that went out would have the consumer deliver the message again", bus.RelayHeaderDelivered, delivered)
			}
			if lines := edgeSessionLogLines(rig.socket.logs.String(), "INFO", verifiedLine, session); len(lines) != 1 || lines[0]["held"] != float64(1) {
				t.Errorf("the socket logged %v once it verified the notice, want one line naming the one notice it held", lines)
			}
			turns := rig.owner.relays.restarts
			for range cap(turns) {
				turns <- struct{}{}
			}
			client.pub(frame.Reply, relayReplyDone)
			testwait.Until(t, fmt.Sprintf("the consumer to acknowledge the message at %d on the probe's done, while the row holds every restart turn", seq), func() (uint64, bool) {
				floor := ackFloorOf(t, rig.owner.consumers, session)
				return floor, floor >= seq
			})
			for range cap(turns) {
				<-turns
			}
			markerSeq := rig.requireMarkerNextByTheGiveUp(t, client, session)
			requireSettledBefore(t, rig.owner.consumers, session, seq, markerSeq)
		})
	}
}
