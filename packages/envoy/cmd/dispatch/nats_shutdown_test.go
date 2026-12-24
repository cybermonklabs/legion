package main

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const exitCloseWarning = "dispatch: NATS close timed out at exit"

// connectDispatchPublisher is the Dispatch server's publisher, made as main makes it (bus.Connect
// over serverClient, with the server's environment and name), with extra after main's options: a
// test passes one to keep a periodic write out of its window, which main never sets. It dials via,
// the NATS server at server or a relay to it, and writes its lines to a buffer of its own
// (bus.WithLogger), so they stay off the default logger these tests swap. The stream is provisioned
// on server first, as a deployment's bus holds it before Dispatch starts. The client connects in
// the background, as main's does, so this waits until it has connected and its reconnect hooks have
// read the deployed subjects, then reads the stream as main's start check does
// (checkStreamAtStart): the test's own traffic follows the publisher's setup.
func connectDispatchPublisher(t *testing.T, server, via string, extra ...bus.ConnectOption) *bus.Client {
	t.Helper()
	bustest.ProvisionStream(t, []string{server}, testnatsstream.Settings{})
	logged := &logtest.Buffer{}
	options := append([]bus.ConnectOption{bus.WithEnvironment(bootEnvironment(nil).lookup), bus.WithName("dispatch")}, extra...)
	options = append(options, bus.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))
	client, err := bus.Connect([]string{via}, serverClient(options...)...)
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	t.Cleanup(client.Close)
	testwait.Until(t, "Dispatch's publisher to connect and read the deployed subjects", func() (string, bool) {
		if client.Connected() && client.HookedConnectionEvents() >= 1 {
			return "", true
		}
		return fmt.Sprintf("connected %t, hooked events %d, logged %s", client.Connected(), client.HookedConnectionEvents(), logged.String()), false
	})
	if exists, err := client.StreamExists(testnats.Context(t)); err != nil || !exists {
		t.Fatalf("Dispatch's publisher read %s: exists %t, %v; want it there", bus.Stream, exists, err)
	}
	return client
}

func TestDispatchNATSExitCloseWhileWriteStalls(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger (logtest.SetDefault).
	for _, name := range []string{"publisher", "agent-stream"} {
		t.Run(name, func(t *testing.T) {
			testnats.RequireSocketQueues(t)
			_, url := testnats.Start(t)
			hold := testnats.StartHandshakeHold(t, url)
			var conn *natsgo.Conn
			var closeClient func()
			if name == "publisher" {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
				publisher := connectDispatchPublisher(t, url, hold.URL())
				conn, closeClient = publisher.Connection(), publisher.Close
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
				start := connectDispatchStream(t, []string{hold.URL()}, nil)
				start.awaitReconciled(t)
				conn, closeClient = start.client.Connection(), start.client.Close
=======
				start := connectDispatchStream(t, []string{hold.URL()}, nil)
				start.awaitStarted(t)
				conn, closeClient = start.client.Connection(), start.client.Close
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			} else {
				env := bootEnvironment(nil)
				var err error
				conn, err = bus.Dial("dispatch-agent-stream", []string{hold.URL()}, env.lookup, serverBus()...)
				if err != nil {
					t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
				}
				closeClient = conn.Close
				t.Cleanup(closeClient)
				testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
			}
			// The fixture thaws in cleanup, after the close and the check that the lock is still held.
			hold.HoldStalledWrite(t, conn)
			if t.Failed() {
				return
			}

			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			var continued time.Time
			started := time.Now()
			testnats.AnswersWithin(t, 10*time.Second, name+" exit close and the defer after it", func() error {
				defer func() { continued = time.Now() }()
				defer closeNATSOnExit(name, closeClient)
				return nil
			})
			testnats.RequireLockHeld(t, conn)
			if elapsed := continued.Sub(started); continued.IsZero() || elapsed > natsExitCloseBound+time.Second {
				t.Fatalf("the defer after the %s close ran after %s, want within %s", name, elapsed, natsExitCloseBound+time.Second)
			}
			if warning := logged.Lines(exitCloseWarning); strings.Count(warning, exitCloseWarning) != 1 ||
				!strings.Contains(warning, "level=WARN") || !strings.Contains(warning, "client="+name+" bound=2s") {
				t.Fatalf("exit close logged %q, want one warning naming client=%s and bound=2s", logged.String(), name)
			}
			t.Logf("the defer after the %s close ran in %s with the socket write still held", name, continued.Sub(started).Round(time.Millisecond))
		})
	}
}

func TestDispatchNATSExitCloseFlushesHealthyPublisher(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger (logtest.SetDefault).
	_, url := testnats.Start(t)
	subscriber := testnats.Connect(t, url)
	defer subscriber.Close()
	const subject = "dispatch.test.exit-close"
	const payload = "flush me at exit"
	sub, err := subscriber.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("register the subscription with NATS: %v", err)
	}

	// Keep periodic writes out of the test. A client PING, unlike Publish, flushes in place.
	publisher := connectDispatchPublisher(t, url, url,
		bus.WithSilentCutPingInterval(stagedPastTheRun),
		bus.WithStreamSubjectsRefresh(stagedPastTheRun))
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	conn := publisher.Connection()
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	start.awaitReconciled(t)
	conn := start.client.Connection()
=======
	start.awaitStarted(t)
	conn := start.client.Connection()
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush setup traffic: %v", err)
	}
	isolatePublisherCloseBuffer(t, conn)
	if err := conn.Publish(subject, []byte(payload)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if buffered, err := conn.Buffered(); err != nil || buffered == 0 {
		t.Fatalf("publisher has %d bytes buffered before exit close: %v; want the publish still buffered", buffered, err)
	}

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	closeNATSOnExit("publisher", publisher.Close)
	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("receive the publisher's buffered message after exit close: %v", err)
	}
	if !conn.IsClosed() {
		t.Fatal("the publisher's connection is still open after exit close")
	}
	if string(msg.Data) != payload {
		t.Fatalf("received %q, want %q", msg.Data, payload)
	}
	if warning := logged.Lines(exitCloseWarning); warning != "" {
		t.Fatalf("healthy exit close logged a timeout: %s", warning)
	}
}

// nats.go v1.55.0's flusher snapshots Conn.bw, but Publish and Close read it under Conn.mu.
// The publisher already received its JetStream replies through that flusher. Give Publish and
// Close a fresh buffer on the same socket so a flusher wake cannot send the test message first.
func isolatePublisherCloseBuffer(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	state := reflect.ValueOf(conn).Elem()
	mu := state.FieldByName("mu")
	if !mu.IsValid() || mu.Type() != reflect.TypeFor[sync.RWMutex]() {
		t.Fatal("nats.go Conn no longer has its mu sync.RWMutex connection lock")
	}
	lock := (*sync.RWMutex)(mu.Addr().UnsafePointer())
	lock.Lock()
	defer lock.Unlock()

	bw := state.FieldByName("bw")
	if !bw.IsValid() || bw.Kind() != reflect.Pointer || bw.IsNil() || bw.Type().Elem().Name() != "natsWriter" {
		t.Fatal("nats.go Conn no longer has an initialized bw *natsWriter")
	}
	bw = reflect.NewAt(bw.Type(), bw.Addr().UnsafePointer()).Elem()
	writer := reflect.New(bw.Type().Elem())
	writer.Elem().Set(bw.Elem())
	buf := writer.Elem().FieldByName("bufs")
	if !buf.IsValid() || buf.Type() != reflect.TypeFor[[]byte]() || buf.Len() != 0 {
		t.Fatal("nats.go publisher does not have an empty bufs []byte after flushing setup traffic")
	}
	reflect.NewAt(buf.Type(), buf.Addr().UnsafePointer()).Elem().SetBytes(nil)
	bw.Set(writer)
}

func TestDispatchCIVerifyWatchEndPreservesCloseReserve(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger (logtest.SetDefault).
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	hold := testnats.StartHandshakeHold(t, url)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	publisher := connectDispatchPublisher(t, url, hold.URL())
	conn := publisher.Connection()
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	start := connectDispatchStream(t, []string{hold.URL()}, nil)
	start.awaitReconciled(t)
	conn := start.client.Connection()
=======
	start := connectDispatchStream(t, []string{hold.URL()}, nil)
	start.awaitStarted(t)
	conn := start.client.Connection()
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	logger := logging.NewWithWriter("ci-reconcile", &logged)
	requests := cistore.NewVerifyWatch(logger)
	writer, err := cistore.OpenWriter(conn, publisher.JS(), logger, requests, cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the CI writer on Dispatch's publisher: %v", err)
	}
	if _, err := writer.VerifyRequests(t.Context()); err != nil {
		t.Fatalf("start and follow the real CI verify requests watch: %v", err)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	// Model a drain that took 24 s: the watch gets only the last second before the exit reserve.
	started := time.Now().Add(-24 * time.Second)
	reserveAt := started.Add(25 * time.Second)
	var ended time.Time
	testnats.AnswersWithin(t, 10*time.Second, "CI verify watch end", func() error {
		endCIVerifyWatch(requests.End, reserveAt)
		ended = time.Now()
		return nil
	})
	testnats.RequireLockHeld(t, conn)
	if earlyOrLate := ended.Sub(reserveAt); earlyOrLate < 0 || earlyOrLate > time.Second {
		t.Errorf("watch end returned %s after shutdown started, want 25–26s", ended.Sub(started))
	}
	if output := logged.String(); !strings.Contains(output, "delete its consumer: context deadline exceeded") &&
		!strings.Contains(output, "dispatch: CI verify watch end timed out at exit") {
		t.Fatalf("watch end did not report the timeout: %s", output)
	}
	t.Logf("the CI verify watch end returned %s after shutdown started with the socket write still held", ended.Sub(started).Round(time.Millisecond))
}

// Taking the watcher's mutex can wait before End reaches its context-aware consumer delete.
func TestDispatchCIVerifyWatchBoundsTheWholeEnd(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger (logtest.SetDefault).
	release, entered := make(chan struct{}), make(chan struct{})
	defer close(release)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	testnats.AnswersWithin(t, 3*time.Second, "CI verify watch with End still blocked", func() error {
		endCIVerifyWatch(func(context.Context) {
			close(entered)
			<-release
		}, time.Now().Add(time.Second))
		return nil
	})
	select {
	case <-entered:
	default:
		t.Fatal("Dispatch did not try to end the watch")
	}
	if warning := logged.Lines("dispatch: CI verify watch end timed out at exit"); !strings.Contains(warning, "context deadline exceeded") {
		t.Fatalf("the blocked watch end logged %q, want the exit deadline", logged.String())
	}
}

func TestDispatchCIVerifyWatchSkipsEndAfterExitDeadline(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	entered := make(chan struct{})
	endCIVerifyWatch(func(context.Context) { close(entered) }, time.Now().Add(-time.Second))
	select {
	case <-entered:
		t.Fatal("Dispatch tried to end the watch after the exit deadline")
	default:
	}
	if warning := logged.Lines("dispatch: CI verify watch end skipped at exit"); !strings.Contains(warning, "level=WARN") {
		t.Fatalf("watch end logged %q, want a skipped warning", logged.String())
	}
	if warning := logged.Lines("dispatch: CI verify watch end timed out at exit"); warning != "" {
		t.Fatalf("a skipped watch end logged a timeout: %s", warning)
	}
}
