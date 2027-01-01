package main

import (
	"fmt"
	"strings"
	"testing"
)

// Key-value, shaped like the pinned webhook redelivery sweeper (redeliver.Sweeper, an exported
// type of an internal package): its state handle comes from s.Open(ctx) (redeliver/state.go:136),
// an exported func field whose one write is the closure webhookSweeper sets
// (cmd/dispatch/redeliver.go:51), which opens envoy_webhook_redelivery (redeliver/sweep.go:57).
// The sweeper's own callers are not all known here (Sweep is used as a value), so the trace
// cannot follow the sweeper to the literal that sets Open. Only the module can name the type, so
// the field's one write in the analyzed code is the function every call through it runs.
func TestNATSFaultKeyValueOneWriteFuncFieldOpensTheHandle(t *testing.T) {
	w := fixtureModule(t, "example.org/internal/fixture", natsResourceDeps, `
import "github.com/nats-io/nats.go"

type KeyValue struct {
	legacy nats.KeyValue
}

func wrap(kv nats.KeyValue) KeyValue { return KeyValue{legacy: kv} }

func open(js nats.JetStreamContext, bucket string) (KeyValue, error) {
	kv, err := js.KeyValue(bucket)
	if err != nil {
		return KeyValue{}, err
	}
	return wrap(kv), nil
}

func (kv KeyValue) Put(key string, value []byte) (uint64, error) { return kv.legacy.Put(key, value) }

func OpenMerge(js nats.JetStreamContext) (KeyValue, error) { return open(js, "fixture_merge") }

type Sweeper struct {
	Open  func() (KeyValue, error)
	state KeyValue
}

func (s *Sweeper) Sweep() error {
	state, err := s.Open()
	if err != nil {
		return err
	}
	s.state = state
	_, err = s.state.Put("cursor", nil)
	return err
}

func Start(js nats.JetStreamContext) func() error {
	s := &Sweeper{Open: func() (KeyValue, error) { return open(js, "fixture_redelivery") }}
	return s.Sweep
}
`)
	var named bool
	for _, v := range natsResourceVias(t, w.nats(), "kv.legacy.Put(key, value)") {
		t.Logf("via %q %q open=%q how=%q", v.Store, v.Name, v.Open, v.How)
		if v.Store == "fixture_merge" {
			t.Errorf("the sweeper's put is on fixture_merge, which its Open never opens: %+v", v)
		}
		named = named || v.Store == "fixture_redelivery"
	}
	if !named {
		t.Errorf("the sweeper's put is not on fixture_redelivery, which the one write of Sweeper.Open opens")
	}
}

// Key-value: the webhook redelivery sweeper's state is opened more than 16 calls below the
// operations that use it (Sweeper.Open, OpenState, bus.EnsureKeyValue and the bus's wrappers,
// under the sweep's own calls), and the trace stopped at 16: its cursor, record and pending-index
// keys at redeliver/state.go:106, :126, :129, index.go:210, :268 and listing.go:622 named no
// bucket. Here the handle is opened 21 calls below its use.
func TestNATSFaultKeyValueHandleOpenedDeepBelowItsUse(t *testing.T) {
	var src strings.Builder
	src.WriteString(`
import "github.com/nats-io/nats.go"

func open0(js nats.JetStreamContext) (nats.KeyValue, error) { return js.KeyValue("fixture_deep") }
`)
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&src, "\nfunc open%d(js nats.JetStreamContext) (nats.KeyValue, error) { return open%d(js) }\n", i, i-1)
	}
	src.WriteString(`
func Use(js nats.JetStreamContext) error {
	kv, err := open20(js)
	if err != nil {
		return err
	}
	_, err = kv.Put("deep", nil)
	return err
}
`)
	w := fixture(t, natsResourceDeps, src.String())
	for _, v := range natsResourceVias(t, w.nats(), `kv.Put("deep", nil)`) {
		t.Logf("via %q %q open=%q how=%q", v.Store, v.Name, v.Open, v.How)
		if v.Store == "fixture_deep" && v.Name == "deep" {
			return
		}
	}
	t.Errorf("the handle open0 opens does not name fixture_deep at its use 21 calls up")
}
