package main

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The wire names of the headers a forward carries its sender's ask for receipts and the receipt it
// owes in (bus.KeptReceiptsHeader, bus.KeptReceiptIDHeader, bus.KeptReceiptKeyHeader,
// bus.KeptReceiptRoleHeader), which TestAKeepCarriesItsReceiptsInItsHeaders in internal/bus pins.
// The rows here store and read the headers by these names, as the listener that forwarded a frame
// and the one that relays it, of the same or another release, do.
const (
	receiptsWire    = "Envoy-Keep-Receipts"
	receiptIDWire   = "Envoy-Receipt-Id"
	receiptKeyWire  = "Envoy-Receipt-Key"
	receiptRoleWire = "Envoy-Receipt-Role"
)

// receiptDaemon is the sender of the rows' role messages that ask for receipts: a Legion daemon's
// own session, the one sender the publish route keeps the ask of (daemonSendsAsItself).
const receiptDaemon = "legion-daemon:EXAMPLE"

// The lines a receipt's send writes (settleOwedReceipt), by their wire text.
const (
	receiptStoredLog  = "listener sent the receipt of a role message its holder's session took"
	receiptRefusedLog = "listener refused the receipt of a role message to its sender"
)

// owedFrame is a role message of role from sender as the publish route or a kept lane's walk
// forwards it to holder, and the headers of that forward: the keep the sender asked for receipts
// under, and the receipt the frame owes, keyed on key. A frame of a sender that asked for none
// carries none.
func owedFrame(role, sender, holder, key string, asks bool) (contracts.Envelope, natsgo.Header, string) {
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+key)
	item.SourceSession = sender
	msgID := bus.ForwardMsgID(item.DedupeKey, contracts.LegacyAgentSubject(holder))
	header := natsgo.Header{}
	header.Set(natsgo.MsgIdHdr, msgID)
	id := ""
	if asks {
		id = "envoy.receipt." + role + "." + msgID
		header.Set(receiptsWire, "true")
		header.Set(receiptIDWire, id)
		header.Set(receiptKeyWire, key)
		header.Set(receiptRoleWire, role)
	}
	return item, header, id
}

// sentTo is every envelope the stream holds on sessionID's agent subject, in stream order.
func sentTo(t *testing.T, client *bus.Client, sessionID string) []contracts.Envelope {
	t.Helper()
	stored, err := readStored(testwait.Context(t), client, contracts.LegacyAgentSubject(sessionID))
	if err != nil {
		t.Fatalf("read %s's agent subject: %v", sessionID, err)
	}
	var found []contracts.Envelope
	for _, message := range stored {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the message at %d on %s's subject: %v", message.Sequence, sessionID, err)
		}
		found = append(found, item)
	}
	return found
}

// countingPublish is a publish seam over Envoy's reports to a sender
// (listenerDeliveryHandlerConfig.publishDeadLetter) that counts each publish, and fails the first
// fail of them with bus.ErrStreamFull, a failure that can pass, before it reaches the stream.
func countingPublish(calls *atomic.Int32, fail int32) func(next func(context.Context, string, contracts.Envelope, string) error) func(context.Context, string, contracts.Envelope, string) error {
	return func(next func(context.Context, string, contracts.Envelope, string) error) func(context.Context, string, contracts.Envelope, string) error {
		return func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
			if calls.Add(1) <= fail {
				return bus.ErrStreamFull
			}
			return next(ctx, subject, item, msgID)
		}
	}
}

// TestTheConsumerHoldSendsNoReceipt: the listener that holds a frame for its session's consumer
// (consumer_hold.go) sends no receipt, though the frame owes one and the consumer's ack floor has
// passed it, since an acknowledgement of the consumer does not mean the session received the
// frame. The relay sends the receipt where it reads the session's done (settleOwedReceipt,
// TestARelaySendsTheReceiptAFrameOwesWhenItsSessionAnswersDone). Each row holds a frame that owes
// the daemon a receipt and has the consumer's floor pass it: in one the session's consumer takes
// it; in the other the session's relay copies the frame to the role's kept lane, since the role's
// claim names another session, and acknowledges it with no frame sent (takeOverFrame), so the
// holder's session never receives it. The hold acknowledges each with no receipt, and the copy
// the second leaves on the kept lane owes a receipt of its own at the role's next holder.
func TestTheConsumerHoldSendsNoReceipt(t *testing.T) {
	t.Parallel()
	t.Run("a frame the session's consumer took", func(t *testing.T) {
		t.Parallel()
		const holder, role, key = "ses_receipt_hold_took", "receipt-took", "legion-outbox:13"
		item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
		rig := startHold(t, holder, holdOptions{item: &item, header: header})
		first := rig.requireHeld(t, 1)
		rig.take(t)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		if sent := append(sentTo(t, rig.harness.client, receiptDaemon), reportsOn(t, rig.harness.client, receiptReports)...); len(sent) != 0 {
			t.Fatalf("the hold sent the daemon %+v, want nothing: the relay sends the receipt at the session's done", sent)
		}
		rig.requireNoWake(t)
	})
	t.Run("a frame the session's relay copied away to the role's next holder", func(t *testing.T) {
		t.Parallel()
		const holder, next, role, key = "ses_receipt_hold_moved", "ses_receipt_hold_next", "receipt-moved", "legion-outbox:14"
		item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
		rig := startHold(t, holder, holdOptions{item: &item, header: header})
		first := rig.requireHeld(t, 1)
		if _, _, err := rig.harness.registry.SetRole(next, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, next, err)
		}
		ctx := testwait.Context(t)
		pull, err := rig.consumers.Pull(ctx, holder, rig.name)
		if err != nil {
			t.Fatalf("pull %s's session consumer as its relay does: %v", holder, err)
		}
		msg, err := pull.Next(ctx)
		pull.Stop()
		if err != nil || msg.StreamSeq != rig.seq {
			t.Fatalf("%s's consumer delivered %d (%v), want the frame at %d", holder, msg.StreamSeq, err, rig.seq)
		}
		relays := &sessionRelays{cfg: rig.harness.config, logger: rig.harness.config.logger}
		frame, _ := readRoleFrame(msg.Data)
		if taken := relays.takeOverFrame(ctx, holder, msg, frame, nil); !taken.handled {
			t.Fatalf("the relay did not copy the frame of %s away though the role's claim names %s", role, next)
		}
		awaitAcked(t, rig.consumers, holder, rig.seq)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		if sent := append(sentTo(t, rig.harness.client, receiptDaemon), reportsOn(t, rig.harness.client, receiptReports)...); len(sent) != 0 {
			t.Fatalf("the daemon holds %+v for a frame the holder's session never received, want nothing", sent)
		}
		if copies := copiesOf(storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)), item.EventID); copies != 1 {
			t.Fatalf("role %s's kept lane holds %d copies of the frame, want the one the relay made", role, copies)
		}
	})
}

// TestAReceiptToASessionWithNoRecordWakesNobody: Envoy's receipt on the agent subject of a session
// with no record, a released Legion agent's or a stopped daemon's, raises no wake and is handed to
// no daemon: it tells its sender that a session took a message, which is no reason to start the
// sender's pod. It is acknowledged once the agent wait is spent. The control is Envoy's dead letter
// to the same kind of session, which still has the session's wake reported.
func TestAReceiptToASessionWithNoRecordWakesNobody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		key  string
		wake bool
	}{
		{"case: a receipt wakes nobody", "envoy.receipt.receipt-released.ses_x", false},
		{"control: a dead letter wakes the session", "envoy.dead-letter.receipt-released.1", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			target := "ses_receipt_released_" + map[bool]string{false: "receipt", true: "letter"}[row.wake]
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), row.key)
			item.Source = "envoy"
			rig := startHold(t, target, holdOptions{session: holdNone, item: &item})
			first := rig.requireHeld(t, 1)
			rig.acks.redeliverNow(t, first)
			rig.requireAcknowledged(t, 2)
			if row.wake {
				rig.requireWake(t)
				return
			}
			rig.requireNoWake(t)
		})
	}
}
