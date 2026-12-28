package main

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// What main's listener tells in the orders that go untold on pull request #14615.
func TestTesterWhatMainTells(t *testing.T) {
	t.Parallel()
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "d1", EventID: "copy", TraceID: "trace"}
	if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, []byte(body))
	if !ok {
		t.Fatal("UNKNOWN: the fixture's delivery has no CI copy")
	}
	input.EventID = "receipt"
	receipt, err := contracts.GitHubCIReceiptForCopy(input, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	reference := contracts.GitHubCICopyReference(copied, receipt)
	const beside = "notifications.agent.ses_tester_bystander"
	for _, row := range []struct {
		name     string
		topic    string
		stored   *contracts.Envelope
		answered bool
	}{
		{"a CI reference under a follow of one event and action", reference.Topic, &reference, false},
		{"a second CI message, after the first was answered", "notifications.github.acme.widgets.ci.>", &receipt, true},
		{"control: nothing was stored for the session", "notifications.team.tester", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			const sessionID = "ses_tester_main"
			first := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", row.topic))
			resume := first.Delivery.ConsumerStart - 1
			last := rig.store(t, beside)
			if row.stored != nil {
				for range 2 {
					ack, err := rig.harness.client.JS().Publish(row.stored.Topic, marshalListenerEnvelope(t, *row.stored))
					if err != nil {
						t.Fatalf("UNKNOWN: store the message: %v", err)
					}
					last = ack.Sequence
				}
			}
			if row.answered {
				resume = last - 1
			}
			if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: last + 1}); err != nil {
				t.Fatalf("UNKNOWN: remove the messages: %v", err)
			}
			told := make([]bool, 0, 2)
			for range 2 {
				answer := rig.subscribe(t, string(mustJSON(t, map[string]any{
					"session_id": sessionID, "self_subscribed": true, "topics": []string{row.topic},
					"delivery": map[string]any{"consumer": true, "epoch": "epoch-2", "resume": map[string]any{"stream_id": rig.streamID(t), "seq": resume}},
				})))
				told = append(told, answer.Delivery.Gap != nil && *answer.Delivery.Gap)
			}
			t.Logf("main tells a gap at the first registration after it: %t, at the second: %t", told[0], told[1])
		})
	}
}
