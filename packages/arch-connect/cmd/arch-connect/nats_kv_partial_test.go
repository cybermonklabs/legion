package main

import (
	"strings"
	"testing"
)

// Key-value, shaped like the pinned shared bus operations (bus.KeyValue.WatchFilteredKeys$1 at
// bus/kv.go:192, the legacy Get and Create at :930 and :941, :991, :1137): one caller's handle
// names its bucket (the interest registry, store/kv.go:250), another caller's handle comes from
// code the trace cannot follow (the webhook redelivery sweeper's state, through an exported func
// field). The bucket the trace names does not take every caller's keys, such as the sweeper's
// pending.* keys, the CI read.* keys and the private-project synced key under envoy_interests.
func TestNATSFaultKeyValuePartlyNamedBucketPairsNothingElse(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

func get(ctx context.Context, kv jetstream.KeyValue, key string) error {
	_, err := kv.Get(ctx, key)
	return err
}

func Interests(ctx context.Context, js jetstream.JetStream) error {
	kv, err := js.KeyValue(ctx, "fixture_interests")
	if err != nil {
		return err
	}
	return get(ctx, kv, "session.one")
}

func Sweep(ctx context.Context, kv jetstream.KeyValue) error {
	return get(ctx, kv, "pending.one")
}
`)
	vias := natsResourceVias(t, w.nats(), "kv.Get(ctx, key)")
	for _, v := range vias {
		t.Logf("via %s %q open=%q", v.Store, v.Name, strings.SplitN(v.Open, ";", 2)[0])
		if v.Store == "fixture_interests" && v.Name == "pending.one" {
			t.Errorf("the interest bucket has the sweeper's key pending.one: %+v", v)
		}
	}
}
