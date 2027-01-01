package main

import (
	"slices"
	"strings"
	"testing"
)

// Key-value, shaped like the pinned bus.KeyValue and kvwatch scans: an operation that sits behind
// a branch the call cannot take is no operation of that call.
//   - drain watches several patterns only where its filtered parameter is true; the single-pattern
//     scan passes false (kvwatch.ScanExistingKeysOn, kvwatch/scan.go:56, reaching WatchKeys at
//     scan.go:162 and never WatchFilteredKeys at scan.go:160).
//   - create retries over a delete marker only where the handle counts its sends; a handle that
//     openHandle makes never gets a send counter (bus.KeyValue.Create, bus/kv.go:875, reaching
//     legacyCreateOverMarker only where kv.sends != nil, which the wrapKeyValue literal at
//     bus/kv.go:132 never sets).
func TestNATSFaultKeyValueBranchTheCallCannotTake(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type Sent func(key string)

type handle struct {
	legacy nats.KeyValue
	watch  jetstream.KeyValue
	sends  Sent
}

func openHandle(ctx context.Context, js nats.JetStreamContext, next jetstream.JetStream, bucket string) (handle, error) {
	legacy, err := js.KeyValue(bucket)
	if err != nil {
		return handle{}, err
	}
	watch, err := next.KeyValue(ctx, bucket)
	if err != nil {
		return handle{}, err
	}
	return handle{legacy: legacy, watch: watch}, nil
}

func (kv handle) countingSends(sent Sent) handle {
	kv.sends = sent
	return kv
}

func (kv handle) create(key string, value []byte) (uint64, error) {
	create := func() (uint64, error) { return kv.legacy.Create(key, value) }
	if kv.sends != nil {
		create = func() (uint64, error) { return kv.createOverMarker(key, value) }
	}
	return create()
}

func (kv handle) createOverMarker(key string, value []byte) (uint64, error) {
	revision, err := kv.legacy.Update(key, value, 0)
	if err == nil {
		return revision, nil
	}
	kv.sends(key)
	return kv.legacy.Update(key, value, revision)
}

func (kv handle) put(key string, value []byte) (uint64, error) {
	if kv.sends != nil {
		return kv.legacy.Update(key, value, 7)
	}
	return kv.legacy.Put(key, value)
}

func drain(ctx context.Context, kv handle, patterns []string, filtered bool) (jetstream.KeyWatcher, error) {
	if filtered {
		return kv.watch.WatchFiltered(ctx, patterns)
	}
	return kv.watch.Watch(ctx, patterns[0])
}

func scanOn(ctx context.Context, kv handle, keys string) (jetstream.KeyWatcher, error) {
	return drain(ctx, kv, []string{keys}, false)
}

func scanFiltered(ctx context.Context, kv handle, keys []string) (jetstream.KeyWatcher, error) {
	return drain(ctx, kv, keys, true)
}

func run(ctx context.Context, js nats.JetStreamContext, next jetstream.JetStream) error {
	agents, err := openHandle(ctx, js, next, "fixture_agents")
	if err != nil {
		return err
	}
	redelivery, err := openHandle(ctx, js, next, "fixture_redelivery")
	if err != nil {
		return err
	}
	counted, err := openHandle(ctx, js, next, "fixture_counted")
	if err != nil {
		return err
	}
	if _, err := scanOn(ctx, agents, "session.*"); err != nil {
		return err
	}
	if _, err := scanFiltered(ctx, redelivery, []string{"pending.day.*", "pending.hour.*"}); err != nil {
		return err
	}
	if _, err := agents.create("session.a", nil); err != nil {
		return err
	}
	if _, err := counted.countingSends(func(string) {}).create("claim.a", nil); err != nil {
		return err
	}
	_, err = redelivery.put("cursor", nil)
	return err
}
`)
	rows := w.nats()
	filtered := natsResourceVias(t, rows, "kv.watch.WatchFiltered(ctx, patterns)")
	if got := natsKVStores(filtered); !slices.Equal(got, []string{"fixture_redelivery"}) {
		t.Errorf("the filtered watch is on buckets %q, want only fixture_redelivery: the single-pattern scan passes filtered=false: %+v", got, filtered)
	}
	single := natsResourceVias(t, rows, "kv.watch.Watch(ctx, patterns[0])")
	if got := natsKVStores(single); !slices.Equal(got, []string{"fixture_agents"}) {
		t.Errorf("the single-pattern watch is on buckets %q, want only fixture_agents: the filtered scan passes filtered=true: %+v", got, single)
	}
	retry := natsResourceVias(t, rows, "kv.legacy.Update(key, value, 0)")
	if got := natsKVStores(retry); !slices.Equal(got, []string{"fixture_counted"}) {
		t.Errorf("the retry over a marker is on buckets %q, want only fixture_counted: only that handle counts its sends: %+v", got, retry)
	}
	counter := natsResourceVias(t, rows, "kv.legacy.Update(key, value, 7)")
	if got := natsKVStores(counter); !slices.Equal(got, []string{""}) {
		t.Errorf("the counted put is on buckets %q, want none: no handle that reaches put counts its sends: %+v", got, counter)
	}
	for _, v := range counter {
		if !strings.Contains(v.Open, "sends") || !strings.Contains(v.Open, "kv.legacy.Put(key, value)") {
			t.Errorf("the counted put should stay open, naming the field sends and the put that runs instead: %+v", v)
		}
	}
}
