package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatsstream"
)

const exitCloseWarning = "dispatch: NATS close timed out at exit"

func connectDispatchPublisher(t *testing.T, server, via string, extra ...envoybustest.ConnectOption) *envoybustest.Client {
	t.Helper()
	envoybustest.ProvisionStream(t, []string{server}, testnatsstream.Settings{})
	logged := &logtest.Buffer{}
	options, err := serverClient("dispatch", bootEnvironment(nil).lookup, natscred.Credential{},
		append(extra, envoybustest.WithLogger(slog.New(slog.NewJSONHandler(logged, nil))))...)
	if err != nil {
		t.Fatal(err)
	}
	client, err := envoybustest.Connect([]string{via}, options...)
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
		t.Fatalf("Dispatch's publisher read %s: exists %t, %v; want it there", testnatsstream.NotificationsStream, exists, err)
	}
	return client
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchNATSExitCloseWhileWriteStalls(t *testing.T) {
	for _, name := range []string{"publisher", "agent-stream"} {
		t.Run(name, func(t *testing.T) {
			testnats.RequireSocketQueues(t)
			_, url := testnats.Start(t)
			hold := testnats.StartHandshakeHold(t, url)
			var conn *natsgo.Conn
			var closeClient func()
			if name == "publisher" {
				publisher := connectDispatchPublisher(t, url, hold.URL())
				conn, closeClient = publisher.Connection(), publisher.Close
			} else {
				env := bootEnvironment(nil)
				var err error
				conn, err = dialAgentStream("dispatch-agent-stream", []string{hold.URL()}, env.lookup, natscred.Credential{})
				if err != nil {
					t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
				}
				closeClient = conn.Close
				t.Cleanup(closeClient)
				testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
			}
			hold.HoldStalledWrite(t, conn)
			if t.Failed() {
				return
			}

			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			fake := clocktest.New(time.Time{})
			entered, resumed := make(chan struct{}), make(chan struct{})
			due := fake.Now().Add(natsExitCloseBound)
			go func() {
				defer close(resumed)
				defer closeNATSOnExit(fake, natsExitClient{name, func() {
					close(entered)
					closeClient()
				}})
			}()
			testwait.Receive(t, name+" close call to start", entered)
			reachExitBound(t, fake, due, resumed)
			testnats.RequireLockHeld(t, conn)
			warning := oneShutdownWarning(t, &logged)
			if warning["client"].String() != name || warning["bound"].Duration() != natsExitCloseBound {
				t.Errorf("close warning attributes = %v, want client=%q and bound=%s", warning, name, natsExitCloseBound)
			}
		})
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestNATSClientsCloseAtExitInOneBound(t *testing.T) {
	testnats.RequireSocketQueues(t)
	dial := func(t *testing.T, name, via string) *natsgo.Conn {
		t.Helper()
		options, err := serverBus(natscred.Credential{})
		if err != nil {
			t.Fatal(err)
		}
		conn, err := envoybustest.Dial(name, []string{via}, bootEnvironment(nil).lookup, options...)
		if err != nil {
			t.Fatalf("dial %s: %v", name, err)
		}
		t.Cleanup(conn.Close)
		testwait.Eventually(t, name+" to connect", conn.IsConnected)
		return conn
	}
	for _, row := range []struct {
		name          string
		held, healthy []string
	}{
		{"two held clients", []string{"held-1", "held-2"}, nil},
		{"a healthy client beside a held one", []string{"held-1"}, []string{"healthy"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			var clients []natsExitClient
			var held []*natsgo.Conn
			for _, name := range row.held {
				hold := testnats.StartHandshakeHold(t, url)
				conn := dial(t, name, hold.URL())
				hold.HoldStalledWrite(t, conn)
				if t.Failed() {
					return
				}
				held = append(held, conn)
				clients = append(clients, natsExitClient{name, conn.Close})
			}
			closers := make(chan uint64, len(row.healthy))
			for _, name := range row.healthy {
				conn := dial(t, name, url)
				clients = append(clients, natsExitClient{name, func() {
					closers <- goroutinetest.ID()
					conn.Close()
				}})
			}

			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			fake := clocktest.New(time.Time{})
			due := fake.Now().Add(natsExitCloseBound)
			resumed := make(chan struct{})
			go func() {
				defer close(resumed)
				closeNATSOnExit(fake, clients...)
			}()
			for _, name := range row.healthy {
				closer := testwait.Receive(t, "the close of "+name+" to start beside a held one", closers)
				testwait.Eventually(t, "the close of "+name+" to return", func() bool { return !goroutinetest.Live(closer) })
			}
			reachExitBound(t, fake, due, resumed)
			for _, conn := range held {
				testnats.RequireLockHeld(t, conn)
			}
			var late []string
			for _, record := range logged.Records() {
				if record.Level < slog.LevelWarn {
					continue
				}
				if record.Level != slog.LevelWarn || record.Message != exitCloseWarning {
					t.Errorf("the exit logged %v, want only %q", record, exitCloseWarning)
				}
				record.Attrs(func(a slog.Attr) bool {
					if a.Key == "client" {
						late = append(late, a.Value.String())
					}
					return true
				})
			}
			if !slices.Equal(late, row.held) {
				t.Errorf("the exit named the late clients %q, want %q", late, row.held)
			}
		})
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchNATSExitCloseFlushesHealthyPublisher(t *testing.T) {
	for _, path := range []struct {
		name  string
		close func(*publisherExit)
	}{
		{name: "deferred", close: (*publisherExit).close},
		{name: "normal-idle captured", close: (*publisherExit).closeCaptured},
	} {
		t.Run(path.name, func(t *testing.T) {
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

			publisher := connectDispatchPublisher(t, url, url,
				envoybustest.WithSilentCutPingInterval(stagedPastTheRun),
				envoybustest.WithStreamSubjectsRefresh(stagedPastTheRun))
			conn := publisher.Connection()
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
			path.close(&publisherExit{clk: clock.Real(), client: publisher})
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
		})
	}
}

func isolatePublisherCloseBuffer(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	state := reflect.ValueOf(conn).Elem()
	lock := testnats.ConnLock(t, conn)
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

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchCIVerifyWatchEndPreservesCloseReserve(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	conn := publisher.Connection()

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	logger := logging.NewWithWriter("dispatch", &logged)
	requests := cirecord.NewVerifyWatch(logger)
	writer, err := cirecord.OpenWriter(conn, publisher.JS(), logger, requests, cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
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

	fake := clocktest.New(time.Time{})
	reserveAt := fake.Now().Add(time.Second)
	entered, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		endCIVerifyWatch(fake, func(ctx context.Context) {
			close(entered)
			requests.End(ctx)
		}, reserveAt)
	}()
	testwait.Receive(t, "CI verify watch to start ending", entered)
	reachExitBound(t, fake, reserveAt, ended)
	testnats.RequireLockHeld(t, conn)
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchCIVerifyWatchEndsItsEndAtTheBoundAndWaitsForItsReturn(t *testing.T) {
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	slog.Info("unrelated background record")
	testwait.Bubble(t, func(t testing.TB) {
		release, entered, bounded := make(chan struct{}), make(chan struct{}), make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		defer letGo()
		fake := clocktest.New(time.Time{})
		due := fake.Now().Add(time.Second)
		done := make(chan struct{})
		go func() {
			defer close(done)
			endCIVerifyWatch(fake, func(ctx context.Context) {
				close(entered)
				<-ctx.Done()
				close(bounded)
				<-release
			}, due)
		}()
		testwait.Receive(t, "the watch's End call to begin", entered)
		fake.AwaitArmedAt(t, "the End call's deadline", due)
		fake.Set(due)
		testwait.Receive(t, "the End call's context to end at its bound", bounded)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the CI verify watch's end returned before its End call returned")
		default:
		}
		letGo()
		testwait.Receive(t, "the CI verify watch's end after its End call's actual return", done)
	})
	cause, _ := oneShutdownWarning(t, &logged)["error"].Any().(error)
	if !errors.Is(cause, context.DeadlineExceeded) {
		t.Errorf("watch timeout cause = %v, want context deadline exceeded", cause)
	}
	for _, levels := range [][]slog.Level{{slog.LevelInfo}, {slog.LevelWarn, slog.LevelWarn}, {slog.LevelWarn, slog.LevelError}} {
		var records []slog.Record
		for _, level := range levels {
			records = append(records, slog.NewRecord(time.Time{}, level, "control", 0))
		}
		if _, one := onlyWarning(records); one {
			t.Errorf("records at %v pass as one warning and no error", levels)
		}
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchCIVerifyWatchSkipsEndAfterExitDeadline(t *testing.T) {
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := clocktest.New(time.Time{})
	deadline := fake.Now().Add(-time.Second)
	entered := make(chan struct{})
	endCIVerifyWatch(fake, func(context.Context) { close(entered) }, deadline)
	select {
	case <-entered:
		t.Fatal("Dispatch tried to end the watch after the exit deadline")
	default:
	}
	warning := oneShutdownWarning(t, &logged)
	if value := warning["deadline"]; value.Kind() != slog.KindTime || !value.Time().Equal(deadline) {
		t.Fatalf("watch skip deadline = %v, want %v", value, deadline)
	}
}

func reachExitBound(t *testing.T, fake *clocktest.Fake, due time.Time, done <-chan struct{}) {
	t.Helper()
	fake.AwaitArmedAt(t, "the shutdown wait's timer", due)
	fake.Set(due.Add(-time.Nanosecond))
	select {
	case <-done:
		t.Fatal("shutdown wait returned before the deadline with its operation still blocked")
	default:
	}
	fake.Set(due)
	testwait.Receive(t, "shutdown to continue once its deadline arrives", done)
}

func oneShutdownWarning(t *testing.T, logged *logtest.Recorder) map[string]slog.Value {
	t.Helper()
	records := logged.Records()
	warning, one := onlyWarning(records)
	if !one {
		t.Fatalf("shutdown diagnostics = %v, want one warning and no error", records)
	}
	fields := map[string]slog.Value{}
	warning.Attrs(func(a slog.Attr) bool {
		fields[a.Key] = a.Value
		return true
	})
	return fields
}

func onlyWarning(records []slog.Record) (slog.Record, bool) {
	loud := slices.DeleteFunc(slices.Clone(records), func(r slog.Record) bool { return r.Level < slog.LevelWarn })
	if len(loud) != 1 || loud[0].Level != slog.LevelWarn {
		return slog.Record{}, false
	}
	return loud[0], true
}
