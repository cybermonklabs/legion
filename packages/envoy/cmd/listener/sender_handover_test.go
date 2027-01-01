package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAHandoverOnlyRemovesWhatTheSuccessorMayNotSeeOfTheOriginalSender(t *testing.T) {
	t.Parallel()
	const sender = "ses_handover_private_sender"
	original := &contracts.EnvelopeSender{
		SessionID: sender, Machine: "original-machine", Cwd: "/original/folder", Title: "original title",
		Roles: []string{privRole, "handover-public-role"},
	}
	for _, row := range []struct {
		name           string
		senderProjects []string
		successor      string
		stamp          *contracts.EnvelopeSender
		want           *contracts.EnvelopeSender
	}{
		{"a narrower successor of the same principal", []string{"PRIV"}, "INFRA", original, &contracts.EnvelopeSender{SessionID: sender}},
		{"an allowed successor keeps the original details", []string{"PRIV"}, "PRIV", original, original},
		{"an allowed successor adds no missing details", []string{"PRIV"}, "PRIV", &contracts.EnvelopeSender{SessionID: sender, Title: "original title"}, &contracts.EnvelopeSender{SessionID: sender, Title: "original title"}},
		{"an allowed successor does not restore an id-only stamp", []string{"PRIV"}, "PRIV", &contracts.EnvelopeSender{SessionID: sender}, &contracts.EnvelopeSender{SessionID: sender}},
		{"a mixed sender loses only the private role", []string{"INFRA", "PRIV"}, "INFRA", original, &contracts.EnvelopeSender{SessionID: sender, Machine: "original-machine", Cwd: "/original/folder", Title: "original title", Roles: []string{"handover-public-role"}}},
		{"a message without a stamp stays without one", []string{"PRIV"}, "PRIV", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			rig.sessionClock.hold()
			private := listedCopy("PRIV")
			private.now = rig.sessionClock.Now
			rig.deps.privateProjects, rig.deps.delivery.private, rig.harness.config.private = private, private, private
			rig.relays.private, rig.relays.cfg.private = private, private
			rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
			senderToken := rig.personPodToken(sender, gatePerson, "PRIV")
			answer := sessionAnswer(sender, gatePerson, rig.caller.JKT())
			answer.Projects = row.senderProjects
			rig.broker.Says(senderToken, answer)
			rig.registerOn(t, senderToken, sender)
			old := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personPodToken(gateReplaced, gatePerson, "PRIV"), gateReplaced)
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(gateReplaced), "original-sender-handover")
			item.Source, item.SourceSession, item.Sender = "agent", sender, row.stamp
			item.PayloadSummary, item.Payload = "ordinary unread direct message", "authored private words stay unchanged"
			if _, err := rig.harness.client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store the predecessor's direct message: %v", err)
			}
			before := receiveFrames(t, old, 1)[0].item
			if before.EventID != item.EventID || !reflect.DeepEqual(before.Sender, row.stamp) {
				t.Fatalf("the predecessor received %s from %+v, want %s from %+v", before.EventID, before.Sender, item.EventID, row.stamp)
			}
			rig.crash(t, gateReplaced, old)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			private.recordRead([]string{"PRIV"}, "", private.now())
			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personPodToken(gateClaimant, gatePerson, row.successor)
			rig.registerOn(t, token, gateClaimant)
			if warnings := rig.claimOn(t, token); len(warnings) > 0 {
				if warning, refused := gateWarning(warnings); refused {
					t.Fatalf("the same-principal handover was refused: %s", warning)
				}
			}
			for {
				received := testwait.Receive(t, "the successor's ordinary direct message", taker.frames).item
				if received.EventID != item.EventID {
					continue
				}
				if !reflect.DeepEqual(received.Sender, row.want) || received.PayloadSummary != item.PayloadSummary || received.Payload != item.Payload {
					t.Fatalf("the %s successor received sender %+v and payload %q, want sender %+v and payload %q", row.successor, received.Sender, received.Payload, row.want, item.Payload)
				}
				break
			}
			rig.awaitHandoverIdle(t, gateRole)
			copies := 0
			for _, stored := range rig.stored(t, contracts.LegacyAgentSubject(gateClaimant)) {
				if stored.item.EventID == item.EventID {
					copies++
					if !reflect.DeepEqual(stored.item.Sender, row.want) {
						t.Errorf("the successor's stored sender is %+v, want %+v", stored.item.Sender, row.want)
					}
				}
			}
			if copies != 1 {
				t.Errorf("the successor has %d stored copies, want one", copies)
			}
			for _, stored := range rig.stored(t, contracts.LegacyAgentSubject(gateReplaced)) {
				if stored.item.EventID == item.EventID && !reflect.DeepEqual(stored.item.Sender, row.stamp) {
					t.Errorf("the predecessor's stored sender changed to %+v, want %+v", stored.item.Sender, row.stamp)
				}
			}
		})
	}
}
