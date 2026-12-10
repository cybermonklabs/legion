package main

import (
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const exitCloseWarning = "dispatch: NATS close timed out at exit"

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
				start := connectDispatchStream(t, []string{hold.URL()}, nil)
				start.awaitReconciled(t)
				conn, closeClient = start.client.Connection(), start.client.Close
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
	start := connectDispatchStream(t, []string{url}, nil,
		bus.WithSilentCutPingInterval(stagedPastTheRun),
		bus.WithKeepInterval(stagedPastTheRun),
		bus.WithStreamSubjectsRefresh(stagedPastTheRun))
	start.awaitReconciled(t)
	conn := start.client.Connection()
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
	closeNATSOnExit("publisher", start.client.Close)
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
