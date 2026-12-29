package main

import (
	"encoding/json"
	"testing"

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
	for _, purpose := range []string{"routine", "architect", ""} {
		data, err := json.Marshal(struct {
			contracts.Envelope
			Purpose string `json:"controller_delivery,omitempty"`
		}{item, purpose})
		if err != nil {
			t.Fatal(err)
		}
		verdict := relays.controllerDeliveryFrame(t.Context(), recipient, "", bus.SessionMessage{Subject: subject, Data: data})
		if (verdict.action == framePass) != (purpose == "") {
			t.Errorf("intake passed a frame with no epoch = %v, want %v (delivery purpose %q)", verdict.action == framePass, purpose == "", purpose)
		}
	}
}
