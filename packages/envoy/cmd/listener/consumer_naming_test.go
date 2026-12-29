package main

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAFixedModeStartRefusedTheBucketsReadStartsAndAGrantedReadOfAConversionStops(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process (t.Setenv of
	seed, public := testnats.User(t)
	stream := "KV_" + consumernames.SessionBucket
	uri := testnats.StartNkeyDenied(t, public, "$JS.API.STREAM.MSG.GET."+stream, "$JS.API.DIRECT.GET."+stream+".>")
	ctx := context.Background()
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	logger := logging.NewWithWriter("test", io.Discard)

	granted, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(granted.Close)
	if err := awaitFixedNaming(ctx, sessionGated(granted), logger, time.Second); !errors.Is(err, bus.ErrConvertedStore) {
		t.Fatalf("a granted fixed-mode start over a converted bucket = %v, want bus.ErrConvertedStore", err)
	}

	t.Setenv("NATS_NKEY_SEED", seed)
	refused, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(refused.Close)
	if err := refused.ReadMarker(ctx); err == nil || !consumerGrantRefused(err) {
		t.Fatalf("the refused read = %v, want the grant's refusal", err)
	}
	if err := awaitFixedNaming(ctx, sessionGated(refused), logger, time.Second); err != nil {
		t.Fatalf("a fixed-mode start whose grant refuses the bucket's read = %v, want the start to go on", err)
	}
}

func sessionGated(consumers *bus.SessionConsumers) gatedConnection {
	return gatedConnection{name: "session consumers", connection: consumers}
}

// If this test fails because it is brittle, delete it.
func TestAFixedModeStartThatCannotReadTheMarkerWaits(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	logger := logging.NewWithWriter("test", io.Discard)
	if err := awaitFixedNaming(context.Background(), sessionGated(consumers), logger, 100*time.Millisecond); err != nil {
		t.Fatalf("a fixed-mode start with no bucket = %v, want the start to go on", err)
	}
	srv.Stop(t)
	const wait = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	started := time.Now()
	err = awaitFixedNaming(ctx, sessionGated(consumers), logger, 100*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) < wait-100*time.Millisecond {
		t.Fatalf("a fixed-mode start with no server = %v after %s, want it to wait out %s unread", err, time.Since(started), wait)
	}
}

func TestAHostListenerReadsNoSelectionMarker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	ctx := context.Background()
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	logger := logging.NewWithWriter("test", io.Discard)
	converted := func(err error) { t.Errorf("the reconnect check stopped the listener: %v", err) }

	if err := guardFixedNaming(ctx, config.Service{}, []gatedConnection{sessionGated(consumers)}, logger, time.Second, converted); !errors.Is(err, bus.ErrConvertedStore) {
		t.Fatalf("control: the guard of a listener of no role over a converted bucket = %v, want bus.ErrConvertedStore", err)
	}
	if err := guardFixedNaming(ctx, config.Service{HostListener: true}, []gatedConnection{sessionGated(consumers)}, logger, time.Second, converted); err != nil {
		t.Fatalf("the guard of a host listener = %v, want the start to go on with no marker read", err)
	}
	if err := guardFixedNaming(ctx, config.Service{NoSessionConsumerGrant: true}, []gatedConnection{sessionGated(consumers)}, logger, time.Second, converted); err != nil {
		t.Fatalf("the guard of a listener whose user holds no session-consumer grant = %v, want the start to go on with no marker read", err)
	}
}
