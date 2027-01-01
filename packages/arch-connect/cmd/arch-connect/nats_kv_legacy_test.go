package main

import (
	"strings"
	"testing"
)

// Key-value, shaped like the pinned shared bus's legacy operations (bus.KeyValue.Put, Create,
// Update, Delete and Get at bus/kv.go:858, :874, :898, :1127 and :376 run kv.legacy.Put and the
// like in a closure): every bucket handle is a bus.KeyValue whose legacy field one function
// writes (wrapKeyValue, bus/kv.go:132) for every bucket the bus opens. The webhook redelivery
// sweeper reaches Put with its state, which it opens through an exported func field
// (redeliver/state.go:136); the merge-state code never calls Put. So the legacy operations are not on all ten buckets, as
// they would be if the trace took every write of the legacy field, one per bucket.
// A call whose own caller opens the handle still names its bucket.
func TestNATSFaultKeyValueLegacyOpOnlyOnItsCallersBucket(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

type handle struct {
	legacy nats.KeyValue
}

func wrap(kv nats.KeyValue) handle { return handle{legacy: kv} }

func openNamed(js nats.JetStreamContext, bucket string) (handle, error) {
	kv, err := js.KeyValue(bucket)
	if err != nil {
		return handle{}, err
	}
	return wrap(kv), nil
}

func watched[T any](h handle, f func() (T, error)) (T, error) { return f() }

func (h handle) put(key string, value []byte) (uint64, error) {
	return watched(h, func() (uint64, error) { return h.legacy.Put(key, value) })
}

func (h handle) get(key string) (nats.KeyValueEntry, error) {
	return watched(h, func() (nats.KeyValueEntry, error) { return h.legacy.Get(key) })
}

func OpenMerge(js nats.JetStreamContext) (handle, error) { return openNamed(js, "fixture_merge") }

func ReadMerge(h handle) error {
	_, err := h.get("merge.one")
	return err
}

func openRedelivery(js nats.JetStreamContext) (handle, error) { return openNamed(js, "fixture_redelivery") }

type Sweeper struct {
	Open  func() (handle, error)
	state handle
}

func (s *Sweeper) openState() error {
	state, err := s.Open()
	if err != nil {
		return err
	}
	s.state = state
	return nil
}

func (s *Sweeper) Sweep() error {
	if err := s.openState(); err != nil {
		return err
	}
	_, err := s.state.put("cursor", nil)
	return err
}

func NewSweeper(js nats.JetStreamContext) *Sweeper {
	open := func() (handle, error) { return openRedelivery(js) }
	return &Sweeper{Open: open}
}

func Backfill(js nats.JetStreamContext) error {
	h, err := openRedelivery(js)
	if err != nil {
		return err
	}
	_, err = h.put("index", nil)
	return err
}
`)
	rows := w.nats()
	check := func(expr, wrong string) {
		t.Helper()
		var unresolved bool
		for _, v := range natsResourceVias(t, rows, expr) {
			t.Logf("%s: via %q %q how=%q", expr, v.Store, v.Name, v.How)
			if v.Store == wrong {
				t.Errorf("%s is on %s, whose handle never reaches it: %+v", expr, wrong, v)
			}
			unresolved = unresolved || v.Store == "" && strings.Contains(v.How, "field legacy")
		}
		if !unresolved {
			t.Errorf("%s has no via that leaves the bucket of the untraced handle unresolved", expr)
		}
	}
	check("h.legacy.Put(key, value)", "fixture_merge")
	check("h.legacy.Get(key)", "fixture_redelivery")
	for _, v := range natsResourceVias(t, rows, "h.legacy.Put(key, value)") {
		if v.Store == "fixture_redelivery" && v.Name == "index" && v.Open == "" {
			return
		}
	}
	t.Errorf("Backfill opens fixture_redelivery and puts index, but no via pairs them")
}
