package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestAKeptCopyTakenByALaterHolderSendsItsSenderAReceipt: a copy the listener kept for a role
// nobody held, and that a later holder of the role took, sends its sender one receipt on the
// sender's agent subject: from Envoy, naming the copy by its event id (source_event_id), under a
// key and a message id of its own, so the stream holds one receipt for each copy however many walks
// forward it. A sender that kept a message for a role learns that a session took it, as it learns
// from a dead letter that none did, so a Legion daemon's notice core sends no second copy to the
// controller after the recipient took the first. The controls are a copy that names no sender, and
// a copy Dispatch's outbox kept that names one (bus.KeptCopyOutbox): each is forwarded and sends
// nothing, the first having nobody to tell and the second being Dispatch's, which an expiry notice
// answers for and no receipt does.
func TestAKeptCopyTakenByALaterHolderSendsItsSenderAReceipt(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "receipt-later-holder"
		holder = "ses_receipt_holder"
		sender = "ses_receipt_sender"
		author = "ses_receipt_outbox_author"
	)
	held := rig.keep(role, listenerCopy(role, sender, "a copy a later holder takes"))
	rig.keep(role, outboxCopy(role, author, "an outbox copy a later holder takes"))
	unnamed := rig.keep(role, listenerCopy(role, "", "a copy that names no sender"))
	startStandIn(t, rig.uri, holder)
	rig.claim(rig.listeners[0], holder, role, liveRoleActEntry)
	rig.waitPassed(role, unnamed.sequence)
	rig.settle(role)

	if forwarded := rig.envelopesOn(contracts.LegacyAgentSubject(holder)); len(forwarded) != 3 {
		t.Fatalf("the holder's agent subject holds %d messages, want all three kept copies", len(forwarded))
	}
	if told := rig.envelopesOn(contracts.LegacyAgentSubject(author)); len(told) != 0 {
		t.Fatalf("the outbox copy's author was sent %+v, want nothing: Dispatch answers for its copy", told)
	}
	letters := rig.envelopesOn(contracts.LegacyAgentSubject(sender))
	if len(letters) != 1 {
		t.Fatalf("the sender's agent subject holds %d messages, want its one receipt: %+v", len(letters), letters)
	}
	receipt := letters[0]
	wantKey := "envoy.receipt." + role + "." + strconv.FormatUint(held.sequence, 10)
	if receipt.Source != "envoy" || receipt.SourceEventID != held.item.EventID || receipt.DedupeKey != wantKey || receipt.SourceSession != "" {
		t.Fatalf("the receipt is %+v, want one from envoy naming event %s under key %s, with no source session", receipt, held.item.EventID, wantKey)
	}
	if !strings.Contains(receipt.Payload, holder) || !strings.Contains(receipt.PayloadSummary, role) {
		t.Fatalf("the receipt's text %q (summary %q) names neither the session that took the copy nor the role", receipt.Payload, receipt.PayloadSummary)
	}
	if senderKey := strings.TrimPrefix(held.item.DedupeKey, bus.PublishDedupePrefix); receipt.SourceDedupeKey != senderKey {
		t.Fatalf("the stored receipt's source_dedupe_key is %q, want the sender's key %q", receipt.SourceDedupeKey, senderKey)
	}
	if letters := rig.envoyLetters(); len(letters) != 0 {
		t.Fatalf("the stream holds dead letters %+v, want none: both copies were taken", letters)
	}
}

// TestADeadLetterAndAReceiptCarryTheSendersKeyAsAField: the dead letter of a kept copy and its
// receipt each carry, in source_dedupe_key, the key the sender gave the message (keptCopyKey), so
// a sender maps either one to the message it published by that field and not by the letter's
// text: a Legion daemon's notice core finds the notice it published under that key. Each row
// reads the field off the JSON the listener stores, for a copy the publish route kept and for a
// takeover's copy, whose own dedupe key is not the sender's and whose message id keeps it.
func TestADeadLetterAndAReceiptCarryTheSendersKeyAsAField(t *testing.T) {
	t.Parallel()
	const role, sender, holder, idempotencyKey = "receipt-key-field", "ses_receipt_key_sender", "ses_receipt_key_holder", "legion-outbox:13"
	stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	at := stored.Time.Add(time.Minute)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: sender, Text: "a kept message"},
		contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+idempotencyKey)
	const frameSeq = 3
	copied := item
	copied.DedupeKey = takenFrameDedupeKey(item.DedupeKey, frameSeq)
	field := func(t *testing.T, what string, letter contracts.Envelope) string {
		t.Helper()
		data, err := json.Marshal(letter)
		if err != nil {
			t.Fatalf("encode the %s: %v", what, err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatalf("decode the %s: %v", what, err)
		}
		key, _ := fields["source_dedupe_key"].(string)
		return key
	}
	for _, tc := range []struct {
		name  string
		item  contracts.Envelope
		msgID string
	}{
		{"a copy the publish route kept", item, bus.KeptMsgID(item.DedupeKey, role)},
		{"a takeover's copy of a frame the publish route forwarded", copied, takenFrameMsgID(item.DedupeKey, role, frameSeq)},
	} {
		held := stored
		held.MsgID = tc.msgID
		letter, _ := keptRoleDeadLetter(role, held, tc.item, at, keptRoleDrop{reason: deadLetterExpired})
		if got := field(t, "dead letter", letter); got != idempotencyKey {
			t.Errorf("%s: the dead letter's source_dedupe_key is %q, want the sender's key %q", tc.name, got, idempotencyKey)
		}
		receipt, _ := keptRoleReceipt(role, held, tc.item, holder, at)
		if got := field(t, "receipt", receipt); got != idempotencyKey {
			t.Errorf("%s: the receipt's source_dedupe_key is %q, want the sender's key %q", tc.name, got, idempotencyKey)
		}
	}
}
