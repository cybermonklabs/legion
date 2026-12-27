package main

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const exitCloseWarning = "dispatch: NATS close timed out at exit"

func connectDispatchPublisher(t *testing.T, server, via string) *envoybus.Publisher {
	t.Helper()
	return connectDispatchPublisherEvery(t, server, via, publishertest.ServerIntervals{})
}

func connectDispatchPublisherEvery(t *testing.T, server, via string, every publishertest.ServerIntervals) *envoybus.Publisher {
	t.Helper()
	publishertest.ProvisionStream(t, []string{server}, testnatsstream.Settings{})
	publisher := publishertest.ConnectServer(t, via, bootEnvironment(nil).lookup, every)
	if exists, err := publisher.StreamExists(testnats.Context(t)); err != nil || !exists {
		t.Fatalf("Dispatch's publisher read %s: exists %t, %v; want it there", envoybus.Stream, exists, err)
	}
	return publisher
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchNATSExitCloseWhileWriteStalls(t *testing.T) {
	for _, name := range []string{"publisher", "agent-stream"} {
		t.Run(name, func(t *testing.T) {
			testnats.RequireSocketQueues(t)
			_, url := testnats.Start(t)
			hold := testnats.StartHandshakeHold(t, url)
			var transport *testnats.Transport
			var closeClient func()
			if name == "publisher" {
				publisher := connectDispatchPublisher(t, url, hold.URL())
				transport, closeClient = testnats.TransportOf(t, publisher), publisher.Close
			} else {
				replies, err := envoybus.ConnectSessionReplies("dispatch-agent-stream", []string{hold.URL()}, bootEnvironment(nil).lookup, "")
				if err != nil {
					t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
				}
				closeClient = replies.Close
				t.Cleanup(closeClient)
				transport = testnats.TransportOf(t, replies)
				transport.AwaitConnected(t)
			}
			transport.HoldStalledWrite(t, hold)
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
				defer closeNATSOnExit(fake, name, func() {
					close(entered)
					closeClient()
				})
			}()
			testwait.Receive(t, name+" close call to start", entered)
			reachExitBound(t, fake, due, resumed)
			transport.RequireLockHeld(t)
			warning := oneShutdownWarning(t, &logged)
			if warning["client"].String() != name || warning["bound"].Duration() != natsExitCloseBound {
				t.Errorf("close warning attributes = %v, want client=%q and bound=%s", warning, name, natsExitCloseBound)
			}
		})
	}
}

//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestDispatchNATSExitCloseFlushesHealthyPublisher(t *testing.T) {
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

	publisher := connectDispatchPublisherEvery(t, url, url,
		publishertest.ServerIntervals{Ping: stagedPastTheRun, SubjectsRefresh: stagedPastTheRun})
	if buffered := publishertest.PublishUnflushed(t, publisher, subject, []byte(payload)); buffered == 0 {
		t.Fatalf("publisher has %d bytes buffered before exit close; want the publish still buffered", buffered)
	}

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	closeNATSOnExit(clock.Real(), "publisher", publisher.Close)
	msg, err := sub.NextMsg(5 * time.Second)
	if err != nil {
		t.Fatalf("receive the publisher's buffered message after exit close: %v", err)
	}
	if !publishertest.ConnectionClosed(t, publisher) {
		t.Fatal("the publisher's connection is still open after exit close")
	}
	if string(msg.Data) != payload {
		t.Fatalf("received %q, want %q", msg.Data, payload)
	}
	if warning := logged.Lines(exitCloseWarning); warning != "" {
		t.Fatalf("healthy exit close logged a timeout: %s", warning)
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
	if len(records) != 1 || records[0].Level != slog.LevelWarn {
		t.Fatalf("shutdown diagnostics = %v, want one warning", records)
	}
	fields := map[string]slog.Value{}
	records[0].Attrs(func(a slog.Attr) bool {
		fields[a.Key] = a.Value
		return true
	})
	return fields
}
