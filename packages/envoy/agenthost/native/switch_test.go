package native

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/cipherclient"
)

func TestNativePathSwitchKeepsOneReceiver(t *testing.T) {
	rig := startHub(t)
	var path atomic.Value
	path.Store("legacy")
	sink := newSink()
	cfg := rig.configOnPath(t, sink, newStore(t), func() string { return path.Load().(string) })
	var registry transport.Registry
	legacyOpened := make(chan *legacyReceiver, 2)
	registry.Register(transport.Today, func(transport.Config) (abi.Inbound, error) {
		inbound := &legacyReceiver{frames: make(chan abi.Frame), stopped: make(chan struct{})}
		legacyOpened <- inbound
		return inbound, nil
	})
	registry.Register(transport.Native, New)
	credential, err := cfg.Broker.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	connection, err := registry.New(cfg, credential)
	if err != nil {
		t.Fatal(err)
	}
	legacy := take(t, legacyOpened)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- connection.Run(ctx) }()
	defer func() {
		cancel()
		if err := take(t, done); !errors.Is(err, context.Canceled) {
			t.Errorf("receiver ended: %v", err)
		}
	}()
	await(t, "legacy receiver", func() bool { return connection.Status().Connected })
	change := func(to string) *cipherclient.Token {
		t.Helper()
		path.Store(to)
		cfg.Broker.Drop(credential)
		answer, err := cfg.Broker.Token(ctx)
		if err != nil {
			t.Fatal(err)
		}
		credential = answer
		return answer
	}
	if err := connection.Switch(ctx, change("native")); err != nil {
		t.Fatal(err)
	}
	take(t, legacy.stopped)
	take(t, rig.beats)
	if status := connection.Status(); status.Transport != transport.Native || !status.Connected || status.Build != "fixture-build" {
		t.Fatalf("after joining native: %+v", status)
	}
	rig.publish(t, testMessage)
	take(t, sink.messages).settle(abi.Evidence{Status: abi.Applied})
	await(t, "receipt over NATS", func() bool { return rig.mail.Handled() == 1 })
	if err := connection.Switch(ctx, &cipherclient.Token{}); err != nil {
		t.Fatal(err)
	}
	if got := connection.Status().Transport; got != transport.Native {
		t.Fatalf("unlabelled answer selected %s", got)
	}
	if err := connection.Switch(ctx, change("legacy")); err != nil {
		t.Fatal(err)
	}
	take(t, legacyOpened)
	await(t, "returned legacy receiver", func() bool {
		status := connection.Status()
		return status.Transport == transport.Today && status.Connected
	})
	if count := rig.ends.Load(); count != 1 {
		t.Fatalf("native receiver sent %d goodbye heartbeats", count)
	}
}

type legacyReceiver struct {
	connected atomic.Bool
	frames    chan abi.Frame
	stopped   chan struct{}
}

func (r *legacyReceiver) Run(ctx context.Context) error {
	r.connected.Store(true)
	<-ctx.Done()
	r.connected.Store(false)
	close(r.stopped)
	return ctx.Err()
}

func (*legacyReceiver) Subscribe(string) error       { return nil }
func (*legacyReceiver) Publish(string, []byte) error { return nil }
func (r *legacyReceiver) Frames() <-chan abi.Frame   { return r.frames }
func (r *legacyReceiver) Connected() bool            { return r.connected.Load() }
func (*legacyReceiver) Flush(context.Context) error  { return nil }
