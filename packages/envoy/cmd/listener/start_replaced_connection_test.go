package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/cirun"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachTryOfAStartStepUsesTheClientsCurrentConnection(t *testing.T) {
	t.Parallel()

	t.Run("a store's open", func(t *testing.T) {
		t.Parallel()
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := parttest.ConnectOn(t, testnats.URL(t), logger)
		var first *natsgo.Conn
		second := startup.OpenStore(startup.New(startup.Config{Logger: logger, Replicas: 1}), client, "CI store", []string{bus.CIStateBucket}, func(conn *natsgo.Conn) (*natsgo.Conn, error) {
			if first == nil {
				first = conn
				parttest.ReplaceConnection(t, client)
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
		client := parttest.ConnectOn(t, uri, logger)
		tokens := callers.NewBrokers(callers.BrokerConfig{
			BrokerURL:        ciphertokentest.NewStubBroker(t).Server.URL,
			AccountTokenFile: "/var/run/secrets/broker/token",
			Origin:           callerstest.Origin,
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			startup.New(startup.Config{Logger: logger, Replicas: 1}).OpenSpentProofs(client, func(conn *natsgo.Conn) error {
				return callers.Auth{Brokers: tokens}.OpenSpentProofs(t.Context(), conn, 1, 0)
			})
		}()
		testwait.Until(t, "the first try to be refused", func() (int, bool) {
			refused := len(parttest.Lines(logs.String(), "spent-proof bucket open failed; retrying", map[string]any{"level": "ERROR"}))
			return refused, refused > 0
		})
		parttest.ReplaceConnection(t, client)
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
		relay := parttest.StartStallRelay(t, uri)
		relay.Stall(subject)
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test-machine", logs)
		client := parttest.ConnectOn(t, relay.Relayed, logger)
		done := make(chan *cirun.CopyEpoch, 1)
		go func() {
			done <- cirun.OpenCopyEpoch(t.Context(), cirun.CopyEpochConfig{Start: startup.New(startup.Config{Logger: logger}), Client: client, Logger: logger})
		}()
		testwait.Next(t, "the first try's read to reach NATS", &relay.Swallowed, func(read string) bool { return read == subject })
		relay.Stall()
		parttest.ReplaceConnection(t, client)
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
