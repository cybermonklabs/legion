package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A send that the listener refuses, because it knows no such session, leaves its idempotency key free.
func TestARefusedSendLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	bustest.ProvisionURL(t, url, 1)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, url)
	const target = "ses_registers_later"
	fields := map[string]any{"idempotency_key": "legion-task-waiting/A-1/attempt/1", "handoff": false}
	for range 2 {
		refused := rig.send(t, target, fields)
		if refused.status != http.StatusNotFound || !strings.HasPrefix(refused.Error, contracts.NoLiveSession+" "+target) {
			t.Fatalf("UNKNOWN: the send to a session nobody knows answered %d %s, want 404 no live session", refused.status, refused.raw)
		}
	}
	rig.register(t, target, nil)
	first := rig.send(t, target, fields)
	t.Logf("OBSERVED: after the registration the same key answered %d %s", first.status, first.raw)
	if first.status != http.StatusOK || strings.Contains(first.raw, `"duplicate":true`) {
		t.Fatalf("the send with the key of the refused one answered %d %s, want it accepted as new", first.status, first.raw)
	}
	again := rig.send(t, target, fields)
	t.Logf("OBSERVED: and once more %d %s", again.status, again.raw)
	if again.status != http.StatusOK || !strings.Contains(again.raw, `"duplicate":true`) {
		t.Fatalf("UNKNOWN: the accepted key answered %d %s the second time, want a duplicate", again.status, again.raw)
	}
}
