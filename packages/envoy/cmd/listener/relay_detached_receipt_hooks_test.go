//go:build testhooks

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A relay's restart plans its consumer on the stream it read, and the create takes the stream's
// name. Where the stream is made again in between, the consumer stands on the new stream, whose
// sequences name other messages: the relay counts the new stream's message as its own and sends its
// role receipt, whatever the old stream's message at that sequence came to.
func TestAConsumerCreatedAcrossAStreamReplacementTakesTheNewStreamsMessagesAsItsOwn(t *testing.T) {
	t.Parallel()
	const sessionID, oldRole, newRole = "ses_replaced_in_create", "replaced-before", "replaced-after"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	fake.Advance(time.Second)
	met := countOutcomes(rig)
	rig.deps.consumers.consumerCounts = newSessionConsumerCounts(met)
	records, logged := newTestRelayLog(t)
	rig.relays.setLog(records)
	rig.relays.setOwned(endlessTerm())
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	oldItem, oldHeader, oldReceipt := owedFrame(oldRole, receiptDaemon, sessionID, "legion-outbox:61", true)
	oldSeq := storeOwed(t, rig, sessionID, oldItem, oldHeader)
	first := standIn.next(t, oldItem)

	creating, hold, release := detachedGate(t)
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { hold(); return nil })
	t.Cleanup(func() { consumers.SetCreateFault(nil) })
	leavePullWaiting(t, rig.harness.client.Conn, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	testwait.Receive(t, "the second run's restart to plan its consumer", creating)
	standIn.reply(first, bus.RelayReplyDone)
	awaitCounts(t, met, outcomeCounts{doneOutcome: 1})
	recreateStream(t, rig.harness.client, false)
	newItem, newHeader, newReceipt := owedFrame(newRole, receiptDaemon, sessionID, "legion-outbox:62", true)
	newSeq := storeOwed(t, rig, sessionID, newItem, newHeader)
	if newSeq != oldSeq {
		t.Fatalf("the plant did not take: the new stream holds its message at %d, want the old one's sequence %d", newSeq, oldSeq)
	}
	remade, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	rig.relays.presenceSweep(remade, 1, rig.relays.presenceReadStarts())
	release()

	standIn.reply(standIn.next(t, newItem), bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, newSeq)
	testwait.Until(t, "the relay's receipts to end", func() (int, bool) {
		pending := rig.relays.lines.pending()
		return pending, pending == 0
	})
	var sent []string
	for _, receipt := range reportsOn(t, rig.harness.client, receiptReports) {
		sent = append(sent, receipt.DedupeKey)
	}
	slices.Sort(sent)
	want := []string{oldReceipt, newReceipt}
	slices.Sort(want)
	if !slices.Equal(sent, want) {
		t.Errorf("the relay sent the role receipts %q, want one for each message, %q", sent, want)
	}
	requireCounts(t, met, outcomeCounts{sentOutcome: 2, redeliveredOutcome: 0, doneOutcome: 2, consumerRestartsMetric + `{reason="` + consumerRestartRedeliver + `"}`: 1})
	if records := relayRecordsIn(logged.String(), relayEventConsumerRecreated, map[string]any{"session_id": sessionID}); len(records) != 1 {
		t.Errorf("the recreation wrote %d consumer_recreated records, want one: %v", len(records), records)
	}
}
