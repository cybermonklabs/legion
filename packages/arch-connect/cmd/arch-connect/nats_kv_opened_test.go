package main

import (
	"encoding/json"
	"testing"
)

func natsViaOpened(t *testing.T, v via) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Opened *struct {
			Symbol string `json:"symbol"`
		} `json:"opened"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields.Opened == nil {
		return ""
	}
	return fields.Opened.Symbol
}

// Key-value, shaped like the pinned listener proof store and Dispatch sweeper: each program's own
// function names its bucket where it opens it (Bucket: bus.DPoPProofBucket in
// main.ensureSpentProofBucket, cmd/listener/brokerauth.go:212; Bucket: bus.WebhookRedeliveryBucket
// in redeliver.OpenState, internal/dispatch/redeliver/sweep.go:57), and a shared function does the
// operation on whichever handle it gets (bus.KeyValue.Get$1, bus/kv.go:376). The joiner places a
// row by its end's function, which alone would draw each bucket's line in both programs. Each via names the code that opens its bucket, so that the joiner can place the line
// where that code runs.
func TestNATSFaultKeyValueViaNamesItsOpener(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

func get(ctx context.Context, kv jetstream.KeyValue, key string) error {
	_, err := kv.Get(ctx, key)
	return err
}

func openSpent(ctx context.Context, js jetstream.JetStream) (jetstream.KeyValue, error) {
	return js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "fixture_spent"})
}

func openState(ctx context.Context, js jetstream.JetStream) (jetstream.KeyValue, error) {
	return js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "fixture_state"})
}

func listener(ctx context.Context, js jetstream.JetStream) error {
	kv, err := openSpent(ctx, js)
	if err != nil {
		return err
	}
	return get(ctx, kv, "proof")
}

func dispatch(ctx context.Context, js jetstream.JetStream) error {
	kv, err := openState(ctx, js)
	if err != nil {
		return err
	}
	return get(ctx, kv, "cursor")
}
`)
	vias := natsResourceVias(t, w.nats(), "kv.Get(ctx, key)")
	want := map[string]string{"fixture_spent": "example.org/fixture.openSpent", "fixture_state": "example.org/fixture.openState"}
	seen := map[string]bool{}
	for _, v := range vias {
		seen[v.Store] = true
		if got := natsViaOpened(t, v); got != want[v.Store] {
			t.Errorf("the via on %s names opener %q, want %q, the function that names the bucket where it opens it: %+v", v.Store, got, want[v.Store], v)
		}
	}
	for store := range want {
		if !seen[store] {
			t.Errorf("the shared read should have a via on %s: %+v", store, vias)
		}
	}
}
