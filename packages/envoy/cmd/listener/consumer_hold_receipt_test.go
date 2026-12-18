package main

import (
	"context"
	"encoding/json"
	"strings"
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
// and the one that decides it, of the same or another release, do.
const (
	receiptsWire    = "Envoy-Keep-Receipts"
	receiptIDWire   = "Envoy-Receipt-Id"
	receiptKeyWire  = "Envoy-Receipt-Key"
	receiptRoleWire = "Envoy-Receipt-Role"
)

// receiptDaemon is the sender of the rows' role messages that ask for receipts: a Legion daemon's
// own session, the one sender the publish route keeps the ask of (daemonSendsAsItself).
const receiptDaemon = "legion-daemon:EXAMPLE"

// The lines a receipt's send writes (sendOwedReceipt), by their wire text.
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

// countingPublish is a publish seam over Envoy's reports to a sender (holdOptions.publish) that
// counts each publish, and fails the first fail of them with bus.ErrStreamFull, a failure that can
// pass, before it reaches the stream.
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

// TestAFrameSendsTheReceiptItOwesOnlyOnceItsHoldersConsumerTookIt: a role message a Legion daemon
// sent under its own session tells the daemon that a session took it only once the holder's
// session consumer acknowledged the frame, not when the stream stored it: the listener that holds
// the frame for that consumer (consumer_hold.go) sends the receipt the frame's headers name, on
// the sender's agent subject, before it acknowledges the frame. A holder that lost its session
// before its consumer took the frame sends none, and its wake is reported as before: the frame
// goes on to the role's kept lane through the takeover, whose next forward owes a receipt of its
// own. A receipt that failed for a reason that can pass holds the frame again, and the next
// delivery sends it under the same id. A sender that is not one subject token is told nothing, and
// a frame that owes no receipt sends none.
func TestAFrameSendsTheReceiptItOwesOnlyOnceItsHoldersConsumerTookIt(t *testing.T) {
	t.Parallel()
	t.Run("a frame its holder's consumer took sends its sender one receipt", func(t *testing.T) {
		t.Parallel()
		const holder, role, key = "ses_receipt_hold_took", "receipt-took", "legion-outbox:13"
		item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
		rig := startHold(t, holder, holdOptions{item: &item, header: header})
		first := rig.requireHeld(t, 1)
		if sent := sentTo(t, rig.harness.client, receiptDaemon); len(sent) != 0 {
			t.Fatalf("the sender was sent %+v before the holder's consumer took the frame, want nothing", sent)
		}
		rig.take(t)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		sent := sentTo(t, rig.harness.client, receiptDaemon)
		if len(sent) != 1 {
			t.Fatalf("the sender's agent subject holds %+v, want the one receipt", sent)
		}
		receipt := sent[0]
		if receipt.Source != "envoy" || receipt.DedupeKey != id || receipt.SourceEventID != item.EventID || receipt.SourceDedupeKey != key || receipt.SourceSession != "" {
			t.Fatalf("the receipt is %+v, want one from envoy under %s naming event %s and the sender's key %s, with no source session", receipt, id, item.EventID, key)
		}
		if !strings.Contains(receipt.Payload, holder) || !strings.Contains(receipt.PayloadSummary, role) {
			t.Fatalf("the receipt's text %q (summary %q) names neither the session that took the message nor the role", receipt.Payload, receipt.PayloadSummary)
		}
		if lines := deliveryRecords(t, rig.harness.logs.String(), receiptStoredLog); len(lines) != 1 || lines[0].Level != "INFO" {
			t.Fatalf("the listener logged %+v for the receipt, want one INFO line", lines)
		}
		rig.requireNoWake(t)
	})
	t.Run("a frame whose holder lost its session before its consumer took it sends no receipt", func(t *testing.T) {
		t.Parallel()
		const holder, role, key = "ses_receipt_hold_lost", "receipt-lost", "legion-outbox:14"
		item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
		rig := startHold(t, holder, holdOptions{item: &item, header: header})
		first := rig.requireHeld(t, 1)
		rig.end(t, false)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		rig.requireWake(t)
		if sent := sentTo(t, rig.harness.client, receiptDaemon); len(sent) != 0 {
			t.Fatalf("the sender was sent %+v for a frame no session of the holder took, want nothing", sent)
		}
	})
	t.Run("a receipt that failed for a reason that can pass is sent at the next delivery", func(t *testing.T) {
		t.Parallel()
		const holder, role, key = "ses_receipt_hold_again", "receipt-again", "legion-outbox:15"
		item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
		var calls atomic.Int32
		rig := startHold(t, holder, holdOptions{item: &item, header: header, publish: countingPublish(&calls, 1)})
		first := rig.requireHeld(t, 1)
		rig.take(t)
		rig.acks.redeliverNow(t, first)
		second := rig.requireHeld(t, 2)
		rig.acks.redeliverNow(t, second)
		rig.requireAcknowledged(t, 3)
		if got := calls.Load(); got != 2 {
			t.Fatalf("the receipt was published %d times, want 2: the one that failed and the one after it", got)
		}
		if sent := sentTo(t, rig.harness.client, receiptDaemon); len(sent) != 1 || sent[0].DedupeKey != id {
			t.Fatalf("the sender's agent subject holds %+v, want the one receipt %s", sent, id)
		}
	})
	t.Run("a sender that is not one subject token is told nothing", func(t *testing.T) {
		t.Parallel()
		const holder, role, key, sender = "ses_receipt_hold_dotted", "receipt-dotted", "legion-outbox:16", "ses.not-one-token"
		item, header, _ := owedFrame(role, sender, holder, key, true)
		var calls atomic.Int32
		rig := startHold(t, holder, holdOptions{item: &item, header: header, publish: countingPublish(&calls, 0)})
		first := rig.requireHeld(t, 1)
		rig.take(t)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		if got := calls.Load(); got != 0 {
			t.Fatalf("the receipt was published %d times, want none: its sender names another session's subject", got)
		}
		if lines := deliveryRecords(t, rig.harness.logs.String(), receiptRefusedLog); len(lines) != 1 || lines[0].Level != "ERROR" {
			t.Fatalf("the listener logged %+v for the refused receipt, want one ERROR line", lines)
		}
	})
	t.Run("a frame that owes no receipt sends none", func(t *testing.T) {
		t.Parallel()
		const holder, role, key, sender = "ses_receipt_hold_unasked", "receipt-unasked", "legion-outbox:17", "ses_receipt_hold_agent"
		item, header, _ := owedFrame(role, sender, holder, key, false)
		var calls atomic.Int32
		rig := startHold(t, holder, holdOptions{item: &item, header: header, publish: countingPublish(&calls, 0)})
		first := rig.requireHeld(t, 1)
		rig.take(t)
		rig.acks.redeliverNow(t, first)
		rig.requireAcknowledged(t, 2)
		if got := calls.Load(); got != 0 {
			t.Fatalf("a report was published %d times for a frame that owes no receipt, want none", got)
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
