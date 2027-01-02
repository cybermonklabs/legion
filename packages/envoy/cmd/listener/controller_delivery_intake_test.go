package main

import (
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestGuardedDeliveryIntakeRefusesAMissingEpoch(t *testing.T) {
	t.Parallel()
	const recipient = "ses_intake_missing_epoch"
	subject := contracts.LegacyAgentSubject(recipient)
	item := listenerTestEnvelope(subject, "dispatch-intake-missing-epoch")
	item.Source = "dispatch"
	relays := &sessionRelays{}
	for _, purpose := range []string{"routine", "search", "architect", "", "unknown", "deliberate"} {
		data, err := json.Marshal(struct {
			contracts.Envelope
			Purpose string `json:"controller_delivery,omitempty"`
		}{item, purpose})
		if err != nil {
			t.Fatal(err)
		}
		verdict := relays.controllerDeliveryFrame(t.Context(), recipient, "", bus.SessionMessage{Subject: subject, Data: data})
		want := frameGivesBack()
		if purpose == contracts.ControllerDeliveryDeliberate {
			want = framePasses()
		}
		if verdict != want {
			t.Errorf("intake of delivery class %q without an epoch: got %v, want %v", purpose, verdict, want)
		}
	}
}

func TestDeliberateDeliveryIntakeRefusesConflictingEvidence(t *testing.T) {
	t.Parallel()
	const recipient = "ses_deliberate_intake"
	subject := contracts.LegacyAgentSubject(recipient)
	relays := &sessionRelays{}
	for _, row := range []struct {
		name, evidence, epoch string
		want                  frameVerdict
	}{
		{"additive marker", `,"dispatch_deliberate":true`, "", framePasses()},
		{"retained class", `,"controller_delivery":"deliberate"`, "", framePasses()},
		{"absent marker", "", "", frameGivesBack()},
		{"guarded epoch", `,"dispatch_deliberate":true`, "7", frameGivesBack()},
		{"guarded class", `,"dispatch_deliberate":true,"controller_delivery":"routine"`, "", frameGivesBack()},
		{"null class", `,"dispatch_deliberate":true,"controller_delivery":null`, "", frameGivesBack()},
		{"false marker", `,"dispatch_deliberate":false`, "", frameGivesBack()},
		{"mis-cased marker", `,"Dispatch_Deliberate":true`, "", frameGivesBack()},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := nats.Header{}
			if row.epoch != "" {
				header.Set(bus.ControllerDeliveryEpochHeader, row.epoch)
			}
			data := []byte(`{"source":"dispatch","event_id":"dispatch-7"` + row.evidence + `}`)
			verdict := relays.controllerDeliveryFrame(t.Context(), recipient, "", bus.SessionMessage{
				Subject: subject, Data: data, Header: header,
			})
			if verdict != row.want {
				t.Errorf("delivery verdict = %v, want %v", verdict, row.want)
			}
		})
	}
}
