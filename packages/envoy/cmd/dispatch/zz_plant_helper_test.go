package main

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// plantPublish stores one dispatch envelope on subject (PLANT helper; never merged).
func plantPublish(t *testing.T, js natsgo.JetStreamContext, subject, id string) {
	t.Helper()
	data, err := json.Marshal(contracts.Envelope{Source: "dispatch", SourceEventID: id, DedupeKey: id, Topic: subject})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(subject, data); err != nil {
		t.Fatalf("PLANT publish on %s: %v", subject, err)
	}
	t.Logf("PLANT published %s on %s", id, subject)
}
