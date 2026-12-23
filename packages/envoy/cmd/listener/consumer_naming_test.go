package main

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A fixed-mode start reads the selection bucket's marker before it runs today's names. A listener
// whose grant holds no read of the bucket, as the listener beside Dispatch and one whose hub never
// gave it the window's grants hold none, starts in the fixed mode even over a converted bucket it
// cannot see. The control is that read itself: it answers an error, so a build that ended its start
// on any failed read would stop the Dispatch listener. The same converted bucket read with a grant
// that allows the read refuses the start.
func TestAFixedModeStartRefusedTheBucketsReadStartsAndAGrantedReadOfAConversionStops(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process (t.Setenv of
	// NATS_NKEY_SEED).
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
	// Control: the refused read is an error, so a start that ended on every failed read would stop.
	if err := refused.ReadMarker(ctx); err == nil || !consumerGrantRefused(err) {
		t.Fatalf("the refused read = %v, want the grant's refusal", err)
	}
	if err := awaitFixedNaming(ctx, sessionGated(refused), logger, time.Second); err != nil {
		t.Fatalf("a fixed-mode start whose grant refuses the bucket's read = %v, want the start to go on", err)
	}
}

// sessionGated is the session consumers as the connection guardFixedNaming gates.
func sessionGated(consumers *bus.SessionConsumers) gatedConnection {
	return gatedConnection{name: "session consumers", connection: consumers}
}

// A fixed-mode start over a server with no selection bucket starts at once; one whose server does
// not answer waits, reading the marker again, and never starts unread.
func TestAFixedModeStartThatCannotReadTheMarkerWaits(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	logger := logging.NewWithWriter("test", io.Discard)
	// Control: with the server answering and no bucket on it, the start goes on.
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

// A host listener reads no selection marker: it connects as the NATS user its host's sessions
// share (natsgrant.Host), which holds no read of the bucket, so a read would only have the server
// log a permissions violation at every start and connect, and it runs fixed names for good. Nor
// does a listener whose configuration says its NATS user holds no session-consumer grant
// (config.Service.NoSessionConsumerGrant), as the listener beside envoy-dispatch's says of
// Dispatch's user (natsgrant.Dispatch), which holds no read of the bucket either.
// Proved over a converted bucket and a user the server lets read it: each guard lets the start go
// on where a read would have refused it, and so returns before it shuts the marker gate
// (GateOnMarker), which only a listener of no role gets. The control is the same guard for a
// listener of no role, which reads the marker and refuses.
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
