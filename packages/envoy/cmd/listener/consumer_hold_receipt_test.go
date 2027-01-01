package main

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const (
	receiptsWire    = "Envoy-Keep-Receipts"
	receiptIDWire   = "Envoy-Receipt-Id"
	receiptKeyWire  = "Envoy-Receipt-Key"
	receiptRoleWire = "Envoy-Receipt-Role"
)

const receiptDaemon = "legion-daemon:EXAMPLE"

const (
	receiptStoredLog  = "listener sent the receipt of a role message its holder's session took"
	receiptRefusedLog = "listener refused the receipt of a role message to its sender"
)

func owedFrame(role, sender, holder, key string, asks bool) (contracts.Envelope, natsgo.Header, string) {
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+key)
	item.SourceSession = sender
	msgID := bus.KeyedMsgID(item, contracts.LegacyAgentSubject(holder))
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
		pull, err := rig.consumers.Pull(ctx, holder, rig.name, nil)
		if err != nil {
			t.Fatalf("pull %s's session consumer as its relay does: %v", holder, err)
		}
		msg, err := pull.Next(ctx)
		pull.Stop()
		if err != nil || msg.StreamSeq != rig.seq {
			t.Fatalf("%s's consumer delivered %d (%v), want the frame at %d", holder, msg.StreamSeq, err, rig.seq)
		}
		relays := &sessionRelays{cfg: rig.harness.config, logger: rig.harness.config.logger, term: endlessTerm()}
		if taken := relays.takeOverCheckedFrame(ctx, holder, "stream-1", msg, checkedStoredFrame(t, msg.Subject, msg.Data), nil); !taken.handled {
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
