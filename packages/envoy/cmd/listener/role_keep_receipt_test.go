package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
)

// keepAsking writes item to role's kept lane as the publish route keeps a Legion daemon's role
// message sent under its own session (daemonSendsAsItself): under bus.KeptMsgID, with the header
// that asks for receipts (receiptsWire). It returns the copy the stream holds for it.
func (r *hourRig) keepAsking(role string, item contracts.Envelope) laneCopy {
	r.t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		r.t.Fatalf("encode event %s: %v", item.EventID, err)
	}
	msg := &natsgo.Msg{Subject: bus.KeptRoleSubject(role), Data: data, Header: natsgo.Header{}}
	msg.Header.Set(natsgo.MsgIdHdr, bus.KeptMsgID(item.DedupeKey, role))
	msg.Header.Set(receiptsWire, "true")
	if _, err := r.client().JS().PublishMsg(msg); err != nil {
		r.t.Fatalf("write event %s to role %s's kept lane asking for receipts: %v", item.EventID, role, err)
	}
	return r.copyOf(role, item.EventID)
}

// frameHeaders is the headers of each frame the stream holds on sessionID's agent subject, by the
// event id of the message it carries, as the stream stores them.
func (r *hourRig) frameHeaders(sessionID string) map[string]natsgo.Header {
	r.t.Helper()
	frames := map[string]natsgo.Header{}
	for _, stored := range r.stored(contracts.LegacyAgentSubject(sessionID)) {
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			r.t.Fatalf("decode the frame at %d on %s's subject: %v", stored.Sequence, sessionID, err)
		}
		raw, err := r.client().JS().GetMsg(bus.Stream, stored.Sequence)
		if err != nil {
			r.t.Fatalf("read the frame at %d on %s's subject with its headers: %v", stored.Sequence, sessionID, err)
		}
		frames[item.EventID] = raw.Header
	}
	return frames
}

// TestAForwardOfAKeptCopyOwesAReceiptOnlyToASenderThatAskedForOne: a copy the listener kept for a
// role nobody held, and that a later holder of the role takes, is forwarded with the receipt it
// owes in its headers when its sender asked for receipts - a Legion daemon's role message under its
// own session (daemonSendsAsItself) - and with none otherwise, and the walk sends the sender
// nothing: the stream's acknowledgement of the forward says the frame is on the holder's subject,
// not that its session read it, so the receipt is sent once the holder's consumer acknowledges the
// frame (TestAFrameSendsTheReceiptItOwesOnlyOnceItsHoldersConsumerTookIt). The owed receipt names
// the forward's own id, the sender's key and the role. The controls are a copy from an agent's
// session, which asked for none and is told nothing; an outbox copy that carries the ask, which
// Dispatch answers for with an expiry notice and no receipt; and a copy that names no sender.
func TestAForwardOfAKeptCopyOwesAReceiptOnlyToASenderThatAskedForOne(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "receipt-later-holder"
		holder = "ses_receipt_holder"
		agent  = "ses_receipt_agent"
		author = "ses_receipt_outbox_author"
	)
	asked := rig.keepAsking(role, listenerCopy(role, receiptDaemon, "a daemon's copy a later holder takes"))
	unasked := rig.keep(role, listenerCopy(role, agent, "an agent's copy a later holder takes"))
	outbox := rig.keepAsking(role, outboxCopy(role, author, "an outbox copy that carries the ask"))
	unnamed := rig.keepAsking(role, listenerCopy(role, "", "a copy that names no sender"))
	startStandIn(t, rig.uri, holder)
	rig.claim(rig.listeners[0], holder, role, liveRoleActEntry)
	rig.waitPassed(role, unnamed.sequence)
	rig.settle(role)

	frames := rig.frameHeaders(holder)
	if len(frames) != 4 {
		t.Fatalf("the holder's agent subject holds %d frames, want all four kept copies", len(frames))
	}
	owed := frames[asked.item.EventID]
	wantID := "envoy.receipt." + role + "." + owed.Get(natsgo.MsgIdHdr)
	wantKey := strings.TrimPrefix(asked.item.DedupeKey, bus.PublishDedupePrefix)
	if owed.Get(receiptsWire) != "true" || owed.Get(receiptIDWire) != wantID || owed.Get(receiptKeyWire) != wantKey || owed.Get(receiptRoleWire) != role {
		t.Fatalf("the daemon's frame carries %v, want the ask and the receipt %s for key %s of role %s", owed, wantID, wantKey, role)
	}
	for what, eventID := range map[string]string{"the agent's copy": unasked.item.EventID, "the outbox copy": outbox.item.EventID, "the copy that names no sender": unnamed.item.EventID} {
		if id := frames[eventID].Get(receiptIDWire); id != "" {
			t.Errorf("%s's frame owes the receipt %s, want none", what, id)
		}
	}
	for _, sender := range []string{receiptDaemon, agent, author} {
		if sent := rig.envelopesOn(contracts.LegacyAgentSubject(sender)); len(sent) != 0 {
			t.Errorf("%s was sent %+v when the stream stored the forward, want nothing", sender, sent)
		}
	}
}

// TestADeadLetterAndAReceiptCarryTheSendersKeyAsAField: the dead letter of a kept copy and its
// receipt each carry, in source_dedupe_key, the key the sender gave the message (keptCopyKey), so
// a sender maps either one to the message it published by that field and not by the letter's
// text: a Legion daemon's notice core finds the notice it published under that key. Each row
// reads the field off the JSON the listener stores, for a copy the publish route kept and for a
// takeover's copy, whose own dedupe key is not the sender's and whose message id keeps it. The
// control is the dead letter of a copy whose sender asked for no receipts: it carries no key, so a
// caller that only named a daemon's session and an outbox key has no letter read as the daemon's.
func TestADeadLetterAndAReceiptCarryTheSendersKeyAsAField(t *testing.T) {
	t.Parallel()
	const role, holder, idempotencyKey = "receipt-key-field", "ses_receipt_key_holder", "legion-outbox:13"
	stored := bus.StoredMessage{Sequence: 7, Time: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC), Keep: bus.Keep{Receipts: true}}
	at := stored.Time.Add(time.Minute)
	item := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: receiptDaemon, Text: "a kept message"},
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
		letter, _ := keptRoleDeadLetter(role, held, tc.item, at, rolenotice.Drop{Reason: rolenotice.Expired})
		if got := field(t, "dead letter", letter); got != idempotencyKey {
			t.Errorf("%s: the dead letter's source_dedupe_key is %q, want the sender's key %q", tc.name, got, idempotencyKey)
		}
		owed := keptCopyReceipt(role, bus.ForwardMsgID(tc.item.DedupeKey, contracts.LegacyAgentSubject(holder)), held, tc.item)
		receipt, _, _ := keptRoleReceipt(owed, tc.item, holder, stored.Time, at)
		if got := field(t, "receipt", receipt); got != idempotencyKey {
			t.Errorf("%s: the receipt's source_dedupe_key is %q, want the sender's key %q", tc.name, got, idempotencyKey)
		}
		unasked := held
		unasked.Keep.Receipts = false
		letter, _ = keptRoleDeadLetter(role, unasked, tc.item, at, rolenotice.Drop{Reason: rolenotice.Expired})
		if got := field(t, "dead letter", letter); got != "" {
			t.Errorf("%s: the dead letter of a copy whose sender asked for no receipts carries source_dedupe_key %q, want none", tc.name, got)
		}
	}
}
