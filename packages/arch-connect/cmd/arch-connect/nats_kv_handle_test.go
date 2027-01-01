package main

import (
	"slices"
	"testing"
)

func natsKVStores(vias []via) []string {
	var stores []string
	for _, v := range vias {
		stores = append(stores, v.Store)
	}
	slices.Sort(stores)
	return slices.Compact(stores)
}

// Key-value, shaped like the pinned kvwatch.Watcher (kvwatch/kvwatch.go:108-334): a watcher keeps
// its bucket handle in a field that its constructor sets and that its watch method sets again,
// with the handle it was made with (Start), with the handle it holds (reread), or with a handle it
// opens again by the bucket name it took from the first one (Rewatch). Three stores each hold their
// own watcher. The CI store's compare-and-swap read (cistore.Store.casRecord, cistore.go:2721-2723)
// uses only the CI bucket, and the chunk collection that the interests and known-session stores
// call with their own watcher's handle (kvchunk.Collect, kvchunk.go:338) uses only those two
// buckets, not every bucket any watcher's field ever holds.
func TestNATSFaultKeyValueHandleFollowsItsOwnWatcher(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

type watcher struct {
	bucket string
	first  jetstream.KeyValue
	kv     jetstream.KeyValue
	js     jetstream.JetStream
}

func newWatcher(js jetstream.JetStream, kv jetstream.KeyValue) *watcher {
	return &watcher{bucket: kv.Bucket(), first: kv, kv: kv, js: js}
}

func (w *watcher) handle() jetstream.KeyValue { return w.kv }

func (w *watcher) watch(kv jetstream.KeyValue) { w.kv = kv }

func (w *watcher) start() { go func() { w.watch(w.first) }() }

func (w *watcher) reread() { w.watch(w.kv) }

func (w *watcher) rewatch(ctx context.Context) error {
	kv, err := w.js.KeyValue(ctx, w.bucket)
	if err != nil {
		return err
	}
	w.watch(kv)
	return nil
}

func open(ctx context.Context, js jetstream.JetStream, bucket string) (*watcher, error) {
	kv, err := js.KeyValue(ctx, bucket)
	if err != nil {
		return nil, err
	}
	w := newWatcher(js, kv)
	w.start()
	return w, nil
}

type ciStore struct{ watcher *watcher }

func (s *ciStore) casRecord(ctx context.Context, key string) error {
	kv := s.watcher.handle()
	_, err := kv.Get(ctx, key)
	return err
}

type registry struct{ watcher *watcher }

func (r *registry) collect(ctx context.Context, chunks []string) error {
	return collect(ctx, r.watcher.handle(), chunks)
}

type known struct{ watcher *watcher }

func (k *known) collect(ctx context.Context, chunks []string) error {
	return collect(ctx, k.watcher.handle(), chunks)
}

func collect(ctx context.Context, kv jetstream.KeyValue, chunks []string) error {
	for _, chunk := range chunks {
		if err := kv.Delete(ctx, chunk); err != nil {
			return err
		}
	}
	return nil
}

func run(ctx context.Context, js jetstream.JetStream, chunks []string) error {
	ci, err := open(ctx, js, "fixture_ci")
	if err != nil {
		return err
	}
	interests, err := open(ctx, js, "fixture_interests")
	if err != nil {
		return err
	}
	sessions, err := open(ctx, js, "fixture_known")
	if err != nil {
		return err
	}
	interests.reread()
	if err := sessions.rewatch(ctx); err != nil {
		return err
	}
	if err := (&ciStore{watcher: ci}).casRecord(ctx, "head"); err != nil {
		return err
	}
	if err := (&registry{watcher: interests}).collect(ctx, chunks); err != nil {
		return err
	}
	return (&known{watcher: sessions}).collect(ctx, chunks)
}
`)
	rows := w.nats()
	read := natsResourceVias(t, rows, "kv.Get(ctx, key)")
	if got := natsKVStores(read); !slices.Equal(got, []string{"fixture_ci"}) {
		t.Errorf("the CI store's read uses buckets %q, want only fixture_ci: %+v", got, read)
	}
	if _, ok := natsResourceFind(read, "nats-kv", "fixture_ci", "head", "read"); !ok {
		t.Errorf("the CI store's read should pair key head with fixture_ci: %+v", read)
	}
	deleted := natsResourceVias(t, rows, "kv.Delete(ctx, chunk)")
	if got := natsKVStores(deleted); !slices.Equal(got, []string{"fixture_interests", "fixture_known"}) {
		t.Errorf("the chunk collection deletes in buckets %q, want only fixture_interests and fixture_known: %+v", got, deleted)
	}
}
