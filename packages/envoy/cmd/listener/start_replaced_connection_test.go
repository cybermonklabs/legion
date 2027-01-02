package main

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func connectForAStart(t *testing.T, uri string, logger *logging.Logger) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{uri}, bus.WithName("start-replaced"), bus.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func replaceConnection(t *testing.T, client *bus.Client) {
	t.Helper()
	closed, hooked := client.Connection(), client.HookedConnectionEvents()
	closed.Close()
	testwait.Until(t, "the client to replace its closed connection and run its reconnect hooks", func() (string, bool) {
		current, runs := client.ConnectedConn(), client.HookedConnectionEvents()
		return fmt.Sprintf("%p after hook run %d", current, runs), current != nil && current != closed && runs > hooked
	})
}

func TestEachTryOfAStartStepUsesTheClientsCurrentConnection(t *testing.T) {
	t.Parallel()

	t.Run("the wait for the copied buckets", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test-machine", logs)
		client := connectForAStart(t, uri, logger)
		start := time.Now()
		fake := clocktest.New(start)
		done := make(chan error, 1)
		go func() {
			done <- awaitCopiedBucketsOn(t.Context(), logger, client.JS, []string{bus.CIStateBucket}, &missingBuckets{}, fake)
		}()
		fake.AwaitArmedAt(t, "the wait's second read", start.Add(bucketWaitInterval))

		replaceConnection(t, client)
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream as the operator: %v", err)
		}
		config, _ := bus.CopiedBucketConfig(bus.CIStateBucket, 1)
		if _, err := js.CreateKeyValue(&config); err != nil {
			t.Fatalf("create the CI state bucket: %v", err)
		}
		fake.Set(start.Add(bucketWaitInterval))
		testwait.Until(t, "the wait to end once its bucket is there", func() ([]time.Time, bool) {
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the wait for the copied buckets = %v, want nil once the bucket is there", err)
				}
				return nil, true
			default:
			}
			armed := fake.Armed()
			if len(armed) > 0 {
				t.Fatalf("the wait asks again at %v with its bucket there and the client on a new connection, want it ended:\n%s", armed, logs.String())
			}
			return armed, false
		})
	})

	t.Run("a store's open", func(t *testing.T) {
		t.Parallel()
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := connectForAStart(t, testnats.URL(t), logger)
		var first *natsgo.Conn
		second := openStartStore(client, logger, "CI store", []string{bus.CIStateBucket}, 1, func(conn *natsgo.Conn) (*natsgo.Conn, error) {
			if first == nil {
				first = conn
				replaceConnection(t, client)
				return nil, natsgo.ErrConnectionClosed
			}
			return conn, nil
		})
		if second == first || second != client.Connection() {
			t.Fatalf("the second try opened on %p, want the client's current connection %p and not the closed %p", second, client.Connection(), first)
		}
	})

	t.Run("the spent-proof bucket's open", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		js := holdSubjects(t, uri, "$KV."+bus.DPoPProofBucket+".>")
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test-machine", logs)
		client := connectForAStart(t, uri, logger)
		tokens := callers.NewBrokers(callers.BrokerConfig{
			BrokerURL:        ciphertokentest.NewStubBroker(t).Server.URL,
			AccountTokenFile: "/var/run/secrets/broker/token",
			Origin:           callerstest.Origin,
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			openSpentProofBucket(client, logger, 1, func(conn *natsgo.Conn) error {
				return callers.Auth{Brokers: tokens}.OpenSpentProofs(t.Context(), conn, 1, 0)
			})
		}()
		testwait.Until(t, "the first try to be refused", func() (int, bool) {
			refused := len(parttest.Lines(logs.String(), "spent-proof bucket open failed; retrying", map[string]any{"level": "ERROR"}))
			return refused, refused > 0
		})
		replaceConnection(t, client)
		if err := js.DeleteStream(otherProgramStream); err != nil {
			t.Fatalf("remove the other program's stream: %v", err)
		}
		if _, opened := testwait.Within(done, triesOnTheNewConnectionWithin); !opened {
			t.Fatalf("the spent-proof bucket did not open within %s of the client's new connection:\n%s", triesOnTheNewConnectionWithin, logs.String())
		}
	})

	t.Run("the CI copies stream's identity", func(t *testing.T) {
		t.Parallel()
		const subject = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
		uri := testnats.URL(t)
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream as the operator: %v", err)
		}
		stream, err := js.AddStream(&natsgo.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}})
		if err != nil {
			t.Fatalf("create the CI copies stream: %v", err)
		}
		relay := startSubjectStallRelay(t, uri)
		relay.stall(subject)
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test-machine", logs)
		client := connectForAStart(t, relay.relayed, logger)
		done := make(chan *ciCopyEpoch, 1)
		go func() { done <- openCICopyEpoch(t.Context(), client, logger, nil) }()
		testwait.Next(t, "the first try's read to reach NATS", &relay.swallowed, func(read string) bool { return read == subject })
		relay.stall()
		replaceConnection(t, client)
		epoch, opened := testwait.Within(done, triesOnTheNewConnectionWithin)
		if !opened {
			t.Fatalf("the CI copies stream's identity was not read within %s of the client's new connection:\n%s", triesOnTheNewConnectionWithin, logs.String())
		}
		if got, want := epoch.Load(), stream.Created.UnixMicro(); got != want {
			t.Fatalf("the CI copies stream's identity = %d, want its creation time %d", got, want)
		}
	})
}

const triesOnTheNewConnectionWithin = 30 * time.Second
