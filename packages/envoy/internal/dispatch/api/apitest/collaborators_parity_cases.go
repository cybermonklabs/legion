//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func InsertEventAt(t *testing.T, database *store.Store, key, eventType string, actor model.Actor, payload any, at time.Time) {
	t.Helper()
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode the actor of a %s event: %v", eventType, err)
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload of a %s event: %v", eventType, err)
	}
	InsertEventRow(t, database, key, eventType, string(actorJSON), string(payloadJSON), at)
}
