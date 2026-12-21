package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestABusMessageThatOptedOutIsNotHandedOffAfterItsWait(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const target = "ses_bus_opt_out"
	withLegionAgent(t, rig.deps, legionAgentEntry(target, "INFRA-204", "implementer"))
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "bus-opt-out")
	msg := &nats.Msg{
		Subject: item.Topic, Data: marshalListenerEnvelope(t, item),
		Header: nats.Header{"Envoy-Handoff": []string{"false"}},
	}
	if _, err := rig.deps.client.JS().PublishMsg(msg, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the bus message: %v", err)
	}
	requireStoredAgentDecision(t, rig.harness, *rig.deps.delivery, target, item.EventID, false)
}

func TestRolePublishesKeepTheirHandoffOptOutAcrossStorageAndForwarding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		kept bool
		bus  bool
	}{
		{name: "HTTP publish to a live role"},
		{name: "HTTP publish kept for the next holder", kept: true},
		{name: "bus publish to a live role", bus: true},
		{name: "bus publish kept for the next holder", kept: true, bus: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			const target, role = "ses_role_opt_out", "role-opt-out"
			topic := contracts.RoleTopicPrefix + role
			client := rig.deps.client
			cfg := *rig.deps.delivery
			claim := func() { claimRoleFor(t, cfg.registry, cfg.sessions, target, role, nil) }
			if !row.kept {
				claim()
			}

			var eventID string
			if row.bus {
				sub, err := client.Conn.Subscribe(topic, coreNATSDeliveryHandler(cfg))
				if err != nil {
					t.Fatalf("subscribe the listener's role handler: %v", err)
				}
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				item := listenerTestEnvelope(topic, "role-opt-out")
				item.SourceSession = sendStateSender
				eventID = item.EventID
				if err := client.Conn.PublishMsg(&nats.Msg{
					Subject: topic, Data: marshalListenerEnvelope(t, item),
					Header: nats.Header{"Envoy-Handoff": []string{"false"}},
				}); err != nil {
					t.Fatalf("publish to the role lane: %v", err)
				}
			} else {
				body, err := json.Marshal(map[string]any{
					"topic": topic, "message": "do not hand it off", "source_session": sendStateSender, "handoff": false,
				})
				if err != nil {
					t.Fatal(err)
				}
				response, _ := publishThrough(rig.deps, string(body))
				want := http.StatusOK
				if row.kept {
					want = http.StatusAccepted
				}
				var answer contracts.Envelope
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != want || answer.EventID == "" {
					t.Fatalf("the publish answered %d %s (%v), want %d with an event id", response.Code, response.Body, err, want)
				}
				eventID = answer.EventID
			}
			if row.kept {
				waitFor(t, "the copy to be kept for the role", func() bool {
					return rig.storedOn(t, bus.KeptRoleSubject(role)) == 1
				})
				assertStoredHandoffHeader(t, client, bus.KeptRoleSubject(role), true)
				claim()
				if err := drainKeptRole(testwait.Context(t), cfg, role, cfg.now); err != nil {
					t.Fatalf("forward the kept role message: %v", err)
				}
			}
			subject := contracts.LegacyAgentSubject(target)
			waitFor(t, "the role forward to be stored", func() bool { return rig.storedOn(t, subject) == 1 })
			stored := assertStoredHandoffHeader(t, client, subject, true)
			var forwarded contracts.Envelope
			if err := json.Unmarshal(stored.Data, &forwarded); err != nil || forwarded.EventID != eventID {
				t.Fatalf("forwarded event %q (%v), want %q", forwarded.EventID, err, eventID)
			}
		})
	}
}

func TestAHandedOverSendKeepsItsHandoffOptOut(t *testing.T) {
	t.Parallel()
	rig := newCopiesRig(t)
	const previous, successor, role = "ses_handoff_previous", "ses_handoff_successor", "handoff-copy"
	const process = "the-previous-process"
	standIn := startCopiesStandIn(t, rig.url, previous, copiesHolderAnswer)
	rig.register(t, previous, map[string]any{"client_instance_id": process})
	grantRoleClaim(t, rig.mux, previous, role, process, false)
	sent := sendThroughRoutes(t, rig.mux, previous, map[string]any{"handoff": false})
	if sent.status != http.StatusOK {
		t.Fatalf("send to the previous session: %d %s", sent.status, sent.raw)
	}
	assertStoredHandoffHeader(t, rig.deps.client, contracts.LegacyAgentSubject(previous), true)
	rig.stopCleanly(t, previous, process, standIn, role)

	// The successor's process leaves the copy unread: a copy its consumer took is skipped with no
	// hand-off at all (consumerTookCopy), so only an unread copy reaches the opt-out.
	rig.startHolder(t, successor)
	rig.claimReplacing(t, successor, role, previous, "")
	waitFor(t, "the direct message to be copied to the replacement session", func() bool {
		return rig.handedOverCopies(t, successor, sent.EventID) == 1
	})
	rig.deregister(t, successor, "")
	withLegionAgent(t, rig.deps, legionAgentEntry(successor, "INFRA-204", "implementer"))
	requireStoredAgentDecision(t, rig.harness, *rig.deps.delivery, successor, sent.EventID, false)
}

func TestASessionRelayRoleCopyKeepsItsHandoffOptOut(t *testing.T) {
	t.Parallel()
	rig := newCopiesRig(t)
	const target, role = "ses_relay_opt_out", "relay-opt-out"
	rig.startTaker(t, target)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "relay-kept-opt-out")
	forward := roleForward{item: item, sessionID: target}.forwarded()
	subject := contracts.LegacyAgentSubject(target)
	client := rig.deps.client
	ack, err := client.PublishStoredAckWithHeader(testwait.Context(t), subject, forward, bus.ForwardMsgID(forward.DedupeKey, subject),
		bus.Keep{}, nats.Header{"Envoy-Handoff": []string{"false"}})
	if err != nil {
		t.Fatalf("store the forwarded role message on the former holder's subject: %v", err)
	}
	awaitAcked(t, rig.consumers, target, ack.Sequence)
	stored := assertStoredHandoffHeader(t, client, bus.KeptRoleSubject(role), true)
	var kept contracts.Envelope
	if err := json.Unmarshal(stored.Data, &kept); err != nil || kept.EventID != item.EventID {
		t.Fatalf("the session relay kept event %q (%v), want %q", kept.EventID, err, item.EventID)
	}
}

func TestATopicPublishStoresItsHandoffOptOutOutsideTheEnvelope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		key  string
	}{
		{name: "without an idempotency key"},
		{name: "with an idempotency key", key: `,"idempotency_key":"topic-opt-out"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newKnownSessionRig(t)
			const subject = "notifications.team.handoff-flag"
			body := `{"topic":"` + subject + `","message":"a topic message","handoff":false` + row.key + `}`
			response, _ := publishThrough(rig.deps, body)
			if response.Code != http.StatusOK {
				t.Fatalf("the topic publish answered %d %s, want 200", response.Code, response.Body)
			}
			stored := assertStoredHandoffHeader(t, rig.deps.client, subject, true)
			if err := contracts.ValidateWire(stored.Data); err != nil {
				t.Fatalf("the stream did not store a valid envelope: %v", err)
			}
			if row.key == "" {
				return
			}
			repeat, _ := publishThrough(rig.deps, `{"topic":"`+subject+`","message":"a retry"`+row.key+`}`)
			if repeat.Code != http.StatusOK {
				t.Fatalf("the keyed retry answered %d %s, want 200", repeat.Code, repeat.Body)
			}
			if last := assertStoredHandoffHeader(t, rig.deps.client, subject, true); last.Sequence != stored.Sequence {
				t.Fatalf("the keyed retry stored sequence %d, want only sequence %d", last.Sequence, stored.Sequence)
			}
		})
	}
}
