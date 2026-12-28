package bus_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type discardingCache struct{}

func (discardingCache) Apply(kvwatch.Entry, kvwatch.Read) {}
func (discardingCache) BeginRead(kvwatch.Read)            {}
func (discardingCache) CompleteRead(kvwatch.Read)         {}

func watchedBucket(t *testing.T, client *bus.Client, uri, bucket string, logger *slog.Logger) (*kvwatch.Watcher, func() []string) {
	t.Helper()
	kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	watcher := kvwatch.New("drain-test", kv, discardingCache{}, kvwatch.WithLogger(logger))
	watcher.Start()
	ctx := testwait.Context(t)
	if err := watcher.WaitReady(ctx); err != nil {
		t.Fatalf("wait for the watcher: %v", err)
	}
	admin := testnats.Connect(t, uri)
	consumers := func() []string { return listedConsumers(t, admin, "KV_"+bucket) }
	if got := consumers(); len(got) != 1 {
		t.Fatalf("consumers before the drain = %v, want the watcher's one", got)
	}
	return watcher, consumers
}

func listedConsumers(t *testing.T, admin *natsgo.Conn, stream string) []string {
	t.Helper()
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	found, err := js.Stream(t.Context(), stream)
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	lister := found.ConsumerNames(t.Context())
	var names []string
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list %s's consumers: %v", stream, err)
	}
	return names
}

func TestADrainHookLosingTheConnectionWarns(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		lose func(t *testing.T, proxy *relayProxy, client *bus.Client) func()
	}{
		{
			name: "the delete is sent while reconnecting",
			lose: func(t *testing.T, proxy *relayProxy, client *bus.Client) func() {
				return func() {
					proxy.refuse.Store(true)
					proxy.drop()
					waitFor(t, "the client to start reconnecting", client.Conn.IsReconnecting)
				}
			},
		},
		{
			name: "the link drops with the delete in flight",
			lose: func(t *testing.T, proxy *relayProxy, client *bus.Client) func() {
				return func() {
					proxy.arm("$JS.API.CONSUMER.DELETE.")
					go func() {
						select {
						case <-proxy.swallowed:
						case <-t.Context().Done():
							return
						}
						proxy.refuse.Store(true)
						proxy.drop()
					}()
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			proxy := startRelayProxy(t, uri)
			logs := captureBusLogs()
			clock := clocktest.New(time.Now())
			client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.Answered(t, bus.WithReplicas(1), bus.WithName(t.Name()), bus.WithLogger(logs.logger), bus.WithClock(clock))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			watcher, _ := watchedBucket(t, client, uri, "drain_hook_lost", logs.logger)
			lose := test.lose(t, proxy, client)
			client.AddDrainHook(func(ctx context.Context) {
				lose()
				watcher.End(ctx)
			})
			watcher.Stop()
			testwait.Returns(t, "the drain to return once the connection was lost", func() { _ = client.Drain(3 * time.Second) })
			waitFor(t, "the drained connection's close to be logged", func() bool {
				return logs.count(t.Name(), "envoy nats connection closed") > 0
			})
			records := warnOrErrorRecords(t, logs)
			for _, record := range records {
				if strings.HasPrefix(record, "ERROR") {
					t.Fatalf("a connection lost during the drain hooks logged %q", records)
				}
			}
			if got, want := strings.Join(records, ", "), "WARN drain-test watcher's consumer was left to the server: the connection was lost before its delete"; got != want {
				t.Fatalf("the drain logged %q, want %q", got, want)
			}
		})
	}
}

func TestASlowDeliveryLeavesTheDrainHooksTheirShare(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReplicas(1), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if _, err := client.SubscribeCore("notifications.role.drain-slow", func(*natsgo.Msg) {
		close(started)
		<-release
	}, "drain-slow"); err != nil {
		t.Fatalf("subscribe the role lane: %v", err)
	}
	if err := client.Conn.Publish("notifications.role.drain-slow", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	const timeout, hooksShare = 2 * time.Second, 600 * time.Millisecond
	deadline := start.Add(timeout)
	began := make(chan struct{}, 1)
	ended := make(chan time.Time, 1)
	client.AddDrainHook(func(ctx context.Context) {
		began <- struct{}{}
		<-ctx.Done()
		ended <- clock.Now()
	})
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	shareEnd := deadline.Add(-hooksShare)
	bus.StandJustBefore(t, clock, shareEnd, "the end of the deliveries' share of the drain")
	bus.RequireNothingYet(t, began, "the drain hooks")
	clock.Set(shareEnd)
	testwait.Until(t, "the drain to run its hooks once the deliveries' share ended", func() (struct{}, bool) {
		select {
		case <-began:
			return struct{}{}, true
		case err := <-drained:
			t.Fatalf("the drain returned %v and never ran its hooks", err)
		default:
		}
		return struct{}{}, false
	})
	bus.EndsOnlyAt(t, clock, deadline, "the drain hooks' context", ended)
	testwait.Receive(t, "the drain to return once its hooks did", drained)
}

func TestADeliveryKeepsTenSecondsOfTheListenersDrain(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReplicas(1), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	started := make(chan struct{})
	release := make(chan struct{})
	finishDelivery := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finishDelivery)
	var delivered atomic.Bool
	if _, err := client.SubscribeCore("notifications.role.drain-window", func(*natsgo.Msg) {
		close(started)
		<-release
		delivered.Store(true)
	}, "drain-window"); err != nil {
		t.Fatalf("subscribe the role lane: %v", err)
	}
	if err := client.Conn.Publish("notifications.role.drain-window", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	const timeout, delivery = 13 * time.Second, 9500 * time.Millisecond
	clock.AwaitArmedAt(t, "the check of the client's connection status, 10 s after its install", start.Add(10*time.Second))
	drainStart := start.Add(time.Millisecond)
	clock.Set(drainStart)
	deadline := drainStart.Add(timeout)
	type observed struct {
		delivered bool
		bounded   bool
	}
	ran := make(chan observed, 1)
	client.AddDrainHook(func(context.Context) {
		ran <- observed{delivered: delivered.Load(), bounded: slices.ContainsFunc(clock.Armed(), deadline.Equal)}
	})
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	shareEnd := deadline.Add(-3 * time.Second)
	clock.AwaitArmedAt(t, "the end of the deliveries' share of the drain", shareEnd)
	clock.Set(drainStart.Add(delivery))
	bus.RequireArmed(t, clock, shareEnd, "the deliveries' share, 9.5 s into the drain")
	bus.RequireNothingYet(t, ran, "the drain hooks")
	finishDelivery()
	if err := testwait.Receive(t, "the drain to return once the delivery finished", drained); err != nil {
		t.Fatalf("a 13 s drain of a 9.5 s delivery returned %v, want none", err)
	}
	select {
	case run := <-ran:
		if !run.delivered || !run.bounded {
			t.Fatalf("the hooks ran with the delivery finished %v, their context ending at the drain's deadline %v; want it finished and their context ending there", run.delivered, run.bounded)
		}
	default:
		t.Fatal("the drain never ran its hooks")
	}
}

func TestAStuckDeliveryStillEndsTheKVWatchers(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	logs := captureBusLogs()
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReplicas(1), bus.WithName(t.Name()), bus.WithLogger(logs.logger), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	watcher, consumers := watchedBucket(t, client, uri, "drain_hook_stuck", logs.logger)
	client.AddDrainHook(watcher.End)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if _, err := client.SubscribeCore("notifications.role.drain-stuck", func(*natsgo.Msg) {
		close(started)
		<-release
	}, "drain-stuck"); err != nil {
		t.Fatalf("subscribe the role lane: %v", err)
	}
	if err := client.Conn.Publish("notifications.role.drain-stuck", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)
	watcher.Stop()
	const timeout = 3 * time.Second
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	shareEnd := start.Add(timeout - timeout*3/10)
	err = bus.EndsOnlyAt(t, clock, shareEnd, "the deliveries' share of the drain", drained)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain error = %v, want deadline exceeded", err)
	}
	if got := consumers(); len(got) != 0 {
		t.Fatalf("consumers right after a drain a stuck delivery held = %v, want none", got)
	}
	if got := strings.Join(warnOrErrorRecords(t, logs), ", "); got != "" {
		t.Fatalf("the drain logged %q, want nothing", got)
	}
}

func TestADrainHookWaitingOnAReadOfItsStreamHoldsBackNoOtherHook(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	logs := captureBusLogs()
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReplicas(1), bus.WithName(t.Name()), bus.WithLogger(logs.logger), bus.WithClock(clocktest.New(time.Now())))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	const heldName, heldBucket, heldProbeEvery = "held-read", "drain_hook_held_read", 2 * kvwatch.ScanIdleTimeout
	kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: heldBucket})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	held := kvwatchtest.NewHeldStreamRead(t, kv.Streams())
	waits := &kvwatchtest.Waits{}
	heldWatcher := kvwatch.New(heldName, bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), held), discardingCache{},
		kvwatch.WithLogger(logs.logger), kvwatch.WithStreamProbeInterval(heldProbeEvery), kvwatch.WithAfterFunc(waits.After))
	heldWatcher.Start()
	waitFor(t, "the held watcher's first read to complete", heldWatcher.Following)
	admin := testnats.Connect(t, uri)
	heldConsumers := func() []string { return listedConsumers(t, admin, "KV_"+heldBucket) }
	if got := heldConsumers(); len(got) != 1 {
		t.Fatalf("the held watcher's consumers before the drain = %v, want its one", got)
	}
	free, freeConsumers := watchedBucket(t, client, uri, "drain_hook_free", logs.logger)

	probe := waits.Armed()
	if probe == nil {
		t.Fatal("the held watcher kept no wait, want its stream probe")
	}
	if probe.Delay() != heldProbeEvery {
		t.Fatalf("the held watcher's kept wait is of %v, want its stream probe's %v", probe.Delay(), heldProbeEvery)
	}
	held.Hold()
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		probe.Fire()
	}()
	testwait.Receive(t, "the held watcher's probe to begin its read of the stream", held.Reached())

	heldReturned := make(chan bool, 1)
	client.AddDrainHook(func(ctx context.Context) {
		heldWatcher.End(ctx)
		heldReturned <- client.Conn.IsDraining()
	})
	client.AddDrainHook(free.End)
	heldWatcher.Stop()
	free.Stop()
	var drainErr error
	readReturnedFirst := false
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		drainErr = client.Drain(10 * time.Second)
		select {
		case <-held.Returned():
			readReturnedFirst = true
		default:
		}
	}()
	t.Cleanup(func() {
		held.Let()
		testwait.Receive(t, "the drain to return at cleanup", drained)
		testwait.Receive(t, "the held watcher's probe to return at cleanup", probed)
		testwait.Receive(t, "the held read of the stream to return once it was let go", held.Returned())
	})

	waitFor(t, "the free watcher's drain hook to end it while the held watcher's read of its stream is held", func() bool {
		return logs.count("", "drain-test watcher ended") == 1
	})
	if got := freeConsumers(); len(got) != 0 {
		t.Fatalf("the free watcher's consumers once its drain hook ended it = %v, want none", got)
	}
	waitFor(t, "the held watcher's drain hook to delete its consumer while its read of the stream is held", func() bool {
		return len(heldConsumers()) == 0
	})
	testwait.Receive(t, "the drain to return while the halted watcher's read of its stream stays held on the connection", drained)
	if drainErr != nil {
		t.Fatalf("drain: %v", drainErr)
	}
	if readReturnedFirst {
		t.Fatal("the held watcher's read of its stream returned before Drain did, while it was still held")
	}
	select {
	case <-held.Returned():
		t.Fatal("the held watcher's read of its stream returned once Drain had returned, while it was still held")
	default:
	}
	select {
	case draining := <-heldReturned:
		if draining {
			t.Fatal("the connection's drain began before the held watcher's drain hook returned")
		}
	default:
		t.Fatal("Drain returned before the held watcher's drain hook did")
	}
	testwait.Receive(t, "the held watcher's probe to end at its halt while its read of the stream is held", probed)
	waitFor(t, "the drained connection's close to be logged", func() bool {
		return logs.count(t.Name(), "envoy nats connection closed") > 0
	})
	if got := strings.Join(warnOrErrorRecords(t, logs), ", "); got != "" {
		t.Fatalf("the drain logged %q, want nothing", got)
	}
	for _, ended := range []string{heldName + " watcher ended", "drain-test watcher ended"} {
		if got := logs.count("", ended); got != 1 {
			t.Fatalf("the drain logged %d %q records, want 1", got, ended)
		}
	}
}
