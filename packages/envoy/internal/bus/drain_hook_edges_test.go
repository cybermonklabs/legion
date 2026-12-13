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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// discardingCache is a kvwatch.Cache that keeps nothing: these tests read the watcher's consumers,
// not what it delivers.
type discardingCache struct{}

func (discardingCache) Apply(kvwatch.Entry, kvwatch.Read) {}
func (discardingCache) BeginRead(kvwatch.Read)            {}
func (discardingCache) CompleteRead(kvwatch.Read)         {}

// watchedBucket opens a bucket on client's connection and returns a watcher on it that has
// finished its first scan, writing its lines through logger, with the server's own view of the
// bucket's consumers through admin.
func watchedBucket(t *testing.T, client *bus.Client, uri, bucket string, logger *slog.Logger) (*kvwatch.Watcher, func() []string) {
	t.Helper()
	return watchedBucketWith(t, client, uri, bucket, logger, t.Context(), nil)
}

func watchedBucketWith(t *testing.T, client *bus.Client, uri, bucket string, logger *slog.Logger, setup context.Context, admin *natsgo.Conn, options ...kvwatch.Option) (*kvwatch.Watcher, func() []string) {
	t.Helper()
	kv, err := bus.EnsureKeyValue(setup, client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	options = append(options, kvwatch.WithLogger(logger))
	watcher := kvwatch.New("drain-test", kv, discardingCache{}, options...)
	watcher.Start()
	// No span of its own: the first scan can end late on a loaded machine with nothing wrong.
	ctx := testwait.Context(t)
	if err := watcher.WaitReady(ctx); err != nil {
		t.Fatalf("wait for the watcher: %v", err)
	}
	if admin == nil {
		admin = testnats.Connect(t, uri)
	}
	consumers := func() []string { return listedConsumers(t, admin, "KV_"+bucket) }
	if got := consumers(); len(got) != 1 {
		t.Fatalf("consumers before the drain = %v, want the watcher's one", got)
	}
	return watcher, consumers
}

// listedConsumers lists the stream's consumers through admin, on a JetStream client whose requests
// wait until the test's own waits on a server give up (testnats.RequestTimeout): the row needs each
// listing answered, and t.Context() has no deadline, so jetstream would otherwise end each request
// at its own five seconds, which a loaded machine can outlast with nothing wrong. The client is made
// for each listing, since the option measures its span when it is made: a listing sent late in the
// row still ends at the give-up and not past it. A listing that fails fails the test (jetstream's
// lister reports its error, where nats.go's older one closes its channel and says nothing), so a
// listing that read nothing is never taken for a stream that carries nothing.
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

// A connection lost while the drain hooks run leaves each watcher's consumer delete unsent, or
// sent with no answer coming: nats.go refuses a publish while reconnecting with the reconnect
// buffer off ("outbound buffer limit exceeded"), and a request already sent waits out its context.
// Neither is a failure of the watcher: the server deletes an ordered consumer whose interest is
// gone on its own (its inactive threshold, 5 s for an ephemeral), so the end is a WARN that says
// the delete was left to the server, never an ERROR. The drain's deadline runs on the client's
// clock (WithClock), which stands still, so only the lost connection ends the hooks' context. The
// server's delete is nats-server's own timer (JsDeleteWaitTimeDefault, 5 s and up to a second more),
// which nothing of the bus reaches, so each case waits for it.
func TestADrainHookLosingTheConnectionWarns(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		// lose cuts the link at the point the case names and returns once nats.go reconnects.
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
			watcher, consumers := watchedBucket(t, client, uri, "drain_hook_lost", logs.logger)
			lose := test.lose(t, proxy, client)
			client.AddDrainHook(func(ctx context.Context) {
				lose()
				watcher.End(ctx)
			})
			watcher.Stop()
			testwait.Returns(t, "the drain to return once the connection was lost", func() { _ = client.Drain(3 * time.Second) })
			// nats.go runs a connection's callbacks on one goroutine, in order, and the close's comes
			// after every error the connection reported before it, so once the close is logged, every
			// line the lost connection had to log is in.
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
			waitFor(t, "the server to delete the consumer it lost interest in", func() bool { return len(consumers()) == 0 })
		})
	}
}

// A delivery that finishes just before the drain's deadline leaves the hooks their share of it:
// the delivery subscriptions drain within all but the drain's last 3 s, or its last 30% when that
// is less, so the hooks and the connection's drain always keep it, however long a delivery takes.
// The drain's deadline and the timers that end its shares run on the client's clock (WithClock),
// and the delivery is held in its handler until the row ends, so it outlasts the deliveries' share
// of a 2 s drain: the hooks run once the clock reaches the end of that share, 600 ms before the
// drain's deadline, and their context ends once the clock reaches that deadline, not before.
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

// The listener drains for 13 s, and its deliveries keep the 10 s they had before the drain hooks:
// a delivery that takes 9.5 s finishes, the drain reports no error, and the hooks still have their
// 3 s once it has (bus's drainHookReserve). The drain's deadline and the timers that end its shares
// run on the client's clock (WithClock): the row holds the delivery in its handler, moves the clock
// to 9.5 s into the drain, the deliveries' share still pending, and then lets the delivery finish.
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
	deadline := start.Add(timeout)
	type observed struct {
		delivered bool
		// bounded is whether a timer due at the drain's deadline, the hooks' context's, was
		// pending on the client's clock while the hooks ran.
		bounded bool
	}
	ran := make(chan observed, 1)
	client.AddDrainHook(func(context.Context) {
		ran <- observed{delivered: delivered.Load(), bounded: slices.ContainsFunc(clock.Armed(), deadline.Equal)}
	})
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(timeout) }()
	shareEnd := deadline.Add(-3 * time.Second)
	clock.AwaitArmedAt(t, "the end of the deliveries' share of the drain", shareEnd)
	clock.Set(start.Add(delivery))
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

// A delivery that outlasts the drain's share for deliveries still lets the hooks end the KV
// watchers, within what is left of the deadline, before the connection closes: closing it with
// the watchers still subscribed would leave their consumers for the server to time out. The drain's
// deadline and the timers that end its shares run on the client's clock (WithClock), and the
// delivery is held in its handler until the row ends: Drain returns once the clock reaches the end
// of the deliveries' share of its 3 s, 2.1 s in, and not before, with its deadline still ahead.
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

// A drain hook that waits on a read of its watcher's bucket's stream holds back no other hook:
// Drain runs its hooks at once and waits for every one before it drains the connection
// (AddDrainHook). The first hook ends a watcher whose stream probe the row fires once its first
// read has completed; the probe's read of the stream, which the watcher counts in flight from
// before its send, is held before that send (kvwatchtest.HeldStreamRead). Its timer clock is
// separate from the client's, so firing that one probe cannot expire the drain or the read.
// That End stops the watcher, deleting its consumer, and then waits for the read
// (kvwatch.Watcher.End). The second hook ends a watcher with nothing held. While the read is
// held, the second watcher's End deletes its consumer and says the watcher ended, the first
// watcher's consumer is deleted too, and neither the first hook nor Drain has returned. Let go,
// the read returns before Drain does, the first hook returns before the connection's drain
// begins, and the drain ends cleanly, each End saying once that its watcher ended. The client's
// clock (WithClock) is a fake the row never moves, so no deadline of the drain or of the held
// read ends a wait the row holds, and the row reads no elapsed time. Nor is it moved at the
// give-up (bus.MovedAtTheGiveUp): that move would end the held hook's context as the row's own
// waits give up, so a row that fails would fail on the move rather than on the wait it names. Run
// one after another, the second hook would wait for the first, whose read only the row lets go,
// and the row fails at its wait for the second watcher's end.
func TestADrainHookWaitingOnAReadOfItsStreamHoldsBackNoOtherHook(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	logs := captureBusLogs()
	name := t.Name()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	setup := bus.WithoutRealClockBound(ctx)
	nativeWait := bus.UntilGiveUp(t)
	start := time.Now()
	clientClock := clocktest.New(start)
	client, err := bus.ConnectLettingRetries(t, bus.ConnectOwningStream, []string{uri}, bus.Answered(t,
		bus.WithReplicas(1), bus.WithName(name), bus.WithLogger(logs.logger), bus.WithClock(clientClock),
		bus.WithKeepClock(clocktest.New(start)), bus.WithStreamSubjectsRefreshClock(clocktest.New(start)),
		bus.WithRequestWait(nativeWait), bus.WithConnectTimeout(nativeWait),
		bus.WithWriteDeadline(nativeWait), bus.WithDrainTimeout(nativeWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	const heldName, heldBucket, heldProbeEvery = "held-read", "drain_hook_held_read", 2 * kvwatch.ScanIdleTimeout
	kv, err := bus.EnsureKeyValue(setup, client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: heldBucket})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	held := kvwatchtest.NewHeldStreamRead(t, kv.Streams())
	heldClock := clocktest.New(start)
	waits := &kvwatchtest.Waits{}
	heldAfter := func(d time.Duration, f func()) kvwatch.Timer {
		if d == heldProbeEvery {
			return waits.After(d, f)
		}
		return heldClock.AfterFunc(d, f)
	}
	heldIdleAfter := func(d time.Duration, f func()) kvwatch.Timer { return heldClock.AfterFunc(d, f) }
	heldWatcher := kvwatch.New(heldName, bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), held), discardingCache{},
		kvwatch.WithLogger(logs.logger), kvwatch.WithStreamProbeInterval(heldProbeEvery),
		kvwatch.WithAfterFunc(heldAfter), kvwatch.WithScanIdleAfterFunc(heldIdleAfter), kvwatch.WithNow(heldClock.Now))
	t.Cleanup(func() { heldWatcher.End(ctx) })
	heldWatcher.Start()
	waitFor(t, "the held watcher's first read to complete", heldWatcher.Following)
	admin := testnats.Connect(t, uri, natsgo.Timeout(nativeWait), natsgo.FlusherTimeout(nativeWait))
	t.Cleanup(admin.Close)
	heldConsumers := func() []string { return listedConsumers(t, admin, "KV_"+heldBucket) }
	if got := heldConsumers(); len(got) != 1 {
		t.Fatalf("the held watcher's consumers before the drain = %v, want its one", got)
	}
	freeAdmin := testnats.Connect(t, uri, natsgo.Timeout(nativeWait), natsgo.FlusherTimeout(nativeWait))
	t.Cleanup(freeAdmin.Close)
	freeClock := clocktest.New(start)
	freeAfter := func(d time.Duration, f func()) kvwatch.Timer { return freeClock.AfterFunc(d, f) }
	free, freeConsumers := watchedBucketWith(t, client, uri, "drain_hook_free", logs.logger, setup, freeAdmin,
		kvwatch.WithAfterFunc(freeAfter), kvwatch.WithScanIdleAfterFunc(freeAfter), kvwatch.WithNow(freeClock.Now))
	t.Cleanup(func() { free.End(ctx) })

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
	t.Cleanup(func() {
		held.Let()
		if t.Failed() {
			cancel()
			client.Close()
		}
		<-probed
	})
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
	// Failure teardown closes the transport only after a verdict, so it cannot supply the read or
	// the clean native drain that the assertions require.
	t.Cleanup(func() {
		held.Let()
		if t.Failed() {
			cancel()
			client.Close()
		}
		<-drained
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
	select {
	case <-drained:
		t.Fatal("Drain returned while the held watcher's read of its stream was held")
	case <-heldReturned:
		t.Fatal("the held watcher's drain hook returned while its read of the stream was held")
	default:
	}

	held.Let()
	testwait.Receive(t, "the drain to return once the held read was let go", drained)
	testwait.Receive(t, "the held watcher's probe to return once its read was let go", probed)
	if drainErr != nil {
		t.Fatalf("drain: %v", drainErr)
	}
	if !readReturnedFirst {
		t.Fatal("Drain returned before the held watcher's read of its stream returned")
	}
	select {
	case draining := <-heldReturned:
		if draining {
			t.Fatal("the connection's drain began before the held watcher's drain hook returned")
		}
	default:
		t.Fatal("Drain returned before the held watcher's drain hook did")
	}
	// nats.go runs a connection's callbacks on one goroutine, in order, and the close's comes after
	// every error the connection reported before it, so once the close is logged, every line the
	// drain had to log is in.
	waitFor(t, "the drained connection's close to be logged", func() bool {
		return logs.count(name, "envoy nats connection closed") > 0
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
