package main

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

func TestSubjectIndexAcksADurableMessageNoSessionNeedsBeforeDecodingIt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	if _, err := harness.registry.Upsert(store.Interest{SessionID: "ses_followed", MachineID: "test-machine"}, []string{"notifications.dispatch.issue.FOLLOWED-1.>"}); err != nil {
		t.Fatalf("register the followed session's interest: %v", err)
	}
	if _, err := harness.registry.Upsert(store.Interest{SessionID: "ses_relayed", MachineID: "test-machine"}, []string{"notifications.dispatch.issue.SELF-1.*"}); err != nil {
		t.Fatalf("register the relayed session's interest: %v", err)
	}
	if err := harness.sessions.Put("ses_relayed", session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "e"}); err != nil {
		t.Fatalf("register the relayed session: %v", err)
	}
	if _, err := harness.registry.Upsert(store.Interest{SessionID: "ses_elsewhere", MachineID: "other-machine"}, []string{contracts.LegacyAgentSubject("ses_elsewhere")}); err != nil {
		t.Fatalf("register another listener's session: %v", err)
	}
	if err := harness.sessions.Put("ses_elsewhere", session.SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Delivery: session.DeliveryConsumer, Epoch: "e"}); err != nil {
		t.Fatalf("register the live session of another listener: %v", err)
	}
	decoded := func() int { return strings.Count(harness.logs.String(), "listener decode failed") }
	undecodable := []byte("not an envelope")

	for _, subject := range []string{
		"notifications.dispatch.issue.OTHER-1.comment",
		"notifications.dispatch.issue.SELF-1.comment",
		contracts.LegacyAgentSubject("ses_elsewhere"),
	} {
		harness.handler(&natsgo.Msg{Subject: subject, Data: undecodable})
		if decoded() != 0 {
			t.Fatalf("a message on %s, which no session here needs from the durable, was decoded", subject)
		}
	}
	if body := deliveredMetrics(t, harness); !strings.Contains(body, `test_messages_delivered{delivery_status="skipped"} 2`) {
		t.Fatalf("delivery metrics %s, want one skip each for the relayed session and the other listener's live session", body)
	}

	for want, subject := range []string{
		"notifications.dispatch.issue.FOLLOWED-1.comment",
		contracts.LegacyAgentSubject("ses_absent"),
	} {
		harness.handler(&natsgo.Msg{Subject: subject, Data: undecodable})
		if decoded() != want+1 {
			t.Fatalf("a message on %s, which the durable path delivers, was not decoded", subject)
		}
	}
}
