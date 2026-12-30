package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionsOwnSubjectCannotOweAnotherHoldersReceipt(t *testing.T) {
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
			const holder, role, key = "ses_receipt_subject", "receipt-subject", "legion-outbox:709"
			session := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			item, header, receiptID := owedFrame(role, receiptDaemon, holder, key, true)
			if _, _, err := rig.harness.registry.SetRole(holder, rig.harness.config.machineID, role, false); err != nil {
				t.Fatal(err)
			}
			subject := contracts.AgentSubject("EXAMPLE", holder)
			header.Set(natsgo.MsgIdHdr, "session-receipt-copy")
			forged, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Header: header, Data: marshalListenerEnvelope(t, item)})
			if err != nil {
				t.Fatal(err)
			}
			frame := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			session.reply(frame, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, forged.Sequence)
			if receipts := reportsOn(t, rig.harness.client, receiptReports); len(receipts) != 0 {
				t.Fatalf("a session-owned subject generated a holder receipt: %+v", receipts)
			}

			_, genuineHeader, _ := owedFrame(role, receiptDaemon, holder, key, true)
			keep := bus.KeepOf(contracts.LegacyAgentSubject(holder), genuineHeader)
			genuine, err := writer.PublishStoredAckKeptFor(testwait.Context(t), contracts.LegacyAgentSubject(holder), item, genuineHeader.Get(natsgo.MsgIdHdr), keep)
			if err != nil || genuine.Duplicate {
				t.Fatalf("the real forward was already stored: %+v, %v", genuine, err)
			}
			frame = session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			session.reply(frame, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, genuine.Sequence)
			requireReceipt(t, rig, item, receiptID, key, holder, role)
		})
	}
}

func TestASessionsReceiptRequestDoesNotSurviveARoleTakeover(t *testing.T) {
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
			rig.relays.cfg.keepPublish = writer.PublishStoredAckKeptFor
			rig.relays.cfg.publishDeadLetter = writer.PublishStoredAs
			const previous, holder, role = "ses_receipt_previous", "ses_receipt_successor", "receipt-takeover"
			startSessionStandIn(t, rig.url, previous, answerDone)
			successor := startSessionStandIn(t, rig.url, holder, nil)
			rig.subscribe(t, consumerRegistration(previous, "epoch-1"))
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			if _, _, err := rig.harness.registry.SetRole(holder, rig.harness.config.machineID, role, false); err != nil {
				t.Fatal(err)
			}
			item, header, _ := owedFrame(role, receiptDaemon, previous, "legion-outbox:710", false)
			header.Set(bus.KeptReceiptsHeader, "true")
			subject := contracts.AgentSubject("EXAMPLE", previous)
			stored, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Header: header, Data: marshalListenerEnvelope(t, item)})
			if err != nil {
				t.Fatal(err)
			}
			awaitAcked(t, rig.consumers, previous, stored.Sequence)
			if err := drainKeptRole(testwait.Context(t), rig.relays.cfg, role, time.Now); err != nil {
				t.Fatal(err)
			}
			frame := successor.receive(t, 1)[0]
			if frame.item.EventID != item.EventID || frame.item.Payload != item.Payload {
				t.Fatalf("the next holder did not receive the taken-over message: %+v", frame.item)
			}
			successor.reply(frame, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, holder, frame.seq)
			if receipts := reportsOn(t, rig.harness.client, receiptReports); len(receipts) != 0 {
				t.Fatalf("a session's receipt request survived takeover: %+v", receipts)
			}
		})
	}
}
