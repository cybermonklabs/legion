package main

import (
 "testing"
 "github.com/sjawhar/envoy/internal/contracts"
 "github.com/sjawhar/envoy/internal/bus"
 "github.com/sjawhar/envoy/internal/testwait"
)

func TestARelayReceiptCannotOccupyAnotherPublicationsStoredIdentity(t *testing.T) {
	t.Parallel()
	for _, keyed := range []bool{false, true} {
		name := "clear"
		if keyed {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newReceiptRelayRig(t, nil)
			writer := rig.harness.client
			if keyed {
				writer = keyedReaderWriter(t, rig.url)
			}
			rig.relays.cfg.publishDeadLetter = writer.PublishStoredAs
			const holder, role, key = "ses_receipt_identity", "receipt-identity", "legion-outbox:708"
			const replayID = "replay:check_run:receipt-epoch:71"
			session := startSessionStandIn(t, rig.url, holder, answerDone)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
			item.SourceSession = ""
			header.Set(bus.KeptReceiptIDHeader, replayID)
			header.Set(bus.KeptReceiptProjectHeader, "EXAMPLE")
			seq := storeOwed(t, rig, holder, item, header)
			requireFrames(t, session.receive(t, 1), item)
			awaitAcked(t, rig.consumers, holder, seq)

			replay := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "the real replay"}, contracts.LegacyAgentSubject("ses_real_replay"), replayID)
			ack, err := writer.PublishStoredAck(testwait.Context(t), replay.Topic, replay, replayID)
			if err != nil || ack.Duplicate {
				t.Fatalf("the receipt occupied the replay identity: %+v, %v", ack, err)
			}
			stored, err := writer.NextStoredMessage(testwait.Context(t), replay.Topic, ack.Sequence)
			if err != nil || string(stored.Data) != string(marshalListenerEnvelope(t, replay)) {
				t.Fatalf("the replay was replaced by a receipt: %+v, %v", stored, err)
			}
			if receipts := reportsOn(t, rig.harness.client, receiptReports); len(receipts) != 0 {
				t.Fatalf("the listener stored a receipt under an unrelated identity: %+v", receipts)
			}
		})
	}
}
