package main

import (
	"strconv"
	"strings"
	"testing"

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
	if letters := rig.envoyLetters(); len(letters) != 0 {
		t.Fatalf("the stream holds dead letters %+v, want none: both copies were taken", letters)
	}
}
