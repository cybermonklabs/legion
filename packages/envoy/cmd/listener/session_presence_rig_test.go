package main

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type presenceRecords struct {
	js  natsgo.JetStreamContext
	kv  natsgo.KeyValue
	met *metrics.Registry
}

func presenceWithoutBucket(rig *sessionConsumerRig, js natsgo.JetStreamContext) *presenceRecords {
	records := &presenceRecords{js: js, met: metrics.New()}
	rig.deps.presence = &presenceWriter{client: rig.harness.client, clock: rig.deps.clk(), logger: rig.harness.config.logger, writes: newPresenceWrites(records.met)}
	return records
}

func keepPresence(t *testing.T, rig *sessionConsumerRig) *presenceRecords {
	t.Helper()
	records := presenceWithoutBucket(rig, rig.harness.client.JS())
	records.makeBucket(t)
	return records
}

func (r *presenceRecords) makeBucket(t *testing.T) {
	t.Helper()
	kv, err := r.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	if err != nil {
		t.Fatalf("make the presence bucket: %v", err)
	}
	r.kv = kv
}

func (r *presenceRecords) read(t *testing.T, sessionID, instance string) (native.Presence, bool) {
	t.Helper()
	key, err := native.PresenceKey(sessionID, instance)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := r.kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return native.Presence{}, false
	}
	if err != nil {
		t.Fatalf("read the presence record %s: %v", key, err)
	}
	record, err := native.DecodePresence(entry.Value())
	if err != nil {
		t.Fatalf("decode the presence record %s: %v: %s", key, err, entry.Value())
	}
	return record, true
}

func (r *presenceRecords) storedAt(t *testing.T, sessionID, instance string) time.Time {
	t.Helper()
	key, err := native.PresenceKey(sessionID, instance)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := r.kv.Get(key)
	if err != nil {
		t.Fatalf("read the presence record %s: %v", key, err)
	}
	return entry.Created()
}

func (r *presenceRecords) requireHeld(t *testing.T, sessionID, when string, want map[string]bool) {
	t.Helper()
	for instance, wanted := range want {
		if _, held := r.read(t, sessionID, instance); held != wanted {
			t.Errorf("%s the bucket holds the record of process %q of %s: %t, want %t", when, instance, sessionID, held, wanted)
		}
	}
}

func (r *presenceRecords) requireOutcomes(t *testing.T, when string, written, failed, unkeyable int64) {
	t.Helper()
	for outcome, want := range map[string]int64{presenceWritten: written, presenceFailed: failed, presenceUnkeyable: unkeyable} {
		if got := termCounter(t, r.met, presenceWritesMetric, `{outcome="`+outcome+`"}`); got != want {
			t.Errorf("%s %s counts %d %s, want %d", when, presenceWritesMetric, got, outcome, want)
		}
	}
}
