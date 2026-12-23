package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const deployedStreamFixtureID = "deployed-stream-fixture"

func deployStreamWithCap(t *testing.T, js nats.JetStreamContext, maxConsumers int) int {
	t.Helper()
	deployed := *streamCfg
	deployed.Subjects = slices.Clone(streamCfg.Subjects)
	deployed.MaxConsumers = maxConsumers
	deployed.Replicas = 1
	deployed.Metadata = map[string]string{StreamIDMetadataKey: deployedStreamFixtureID}
	info, err := js.AddStream(&deployed)
	if err != nil {
		t.Fatalf("deploy the stream with a consumer cap of %d: %v", maxConsumers, err)
	}
	return info.Config.MaxConsumers
}

func consumerCapFixture(t *testing.T) (string, nats.JetStreamContext) {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return uri, js
}

func TestAStartRaisesAnUncappedStreamAndTheKeeperPutsBackACapAnOperatorLoweredOrUnset(t *testing.T) {
	t.Parallel()
	t.Run("a deployed stream with no cap is raised to the compiled cap by the start", func(t *testing.T) {
		uri, js := consumerCapFixture(t)
		if deployed := deployStreamWithCap(t, js, 0); deployed != -1 && deployed != 0 {
			t.Fatalf("the deployed stream's consumer cap = %d, want the -1 or 0 a server answers for a stream deployed without one", deployed)
		}

		kept := time.Now()
		keepClock := clocktest.New(kept)
		client, err := ConnectOwningStream([]string{uri}, answered(t, WithKeepClock(keepClock))...)
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)
		keepClock.AwaitArmedAt(t, "the keeper's first period, on the keeper's clock (WithKeepClock)", kept.Add(defaultKeepInterval))

		if capped := deployedStream(t, js); capped.Config.MaxConsumers != streamMaxConsumers {
			t.Fatalf("the stream's consumer cap after the start = %d, want %d", capped.Config.MaxConsumers, streamMaxConsumers)
		}
		if passes := client.keepPasses.Load(); passes != 0 {
			t.Fatalf("the keeper ran %d passes before the row read the cap; the row needs the start's own write", passes)
		}
	})

	t.Run("a cap an operator lowered is put back by the keeper", func(t *testing.T) {
		uri, js := consumerCapFixture(t)
		if deployed := deployStreamWithCap(t, js, streamMaxConsumers); deployed != streamMaxConsumers {
			t.Fatalf("the deployed stream's consumer cap = %d, want the %d it was deployed with", deployed, streamMaxConsumers)
		}
		client, err := ConnectOwningStream([]string{uri}, answered(t, WithKeepInterval(testKeepInterval))...)
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)

		lowered := deployedStream(t, js).Config
		lowered.MaxConsumers = streamMaxConsumers / 2
		down, err := js.UpdateStream(&lowered)
		if err != nil {
			t.Fatalf("operator lowering of the cap: %v", err)
		}
		if down.Config.MaxConsumers != streamMaxConsumers/2 {
			t.Fatalf("the stream's consumer cap after the operator lowered it = %d, want %d", down.Config.MaxConsumers, streamMaxConsumers/2)
		}
		awaitKept(t, js, Stream, "the consumer cap over a stream the operator lowered", func(info *nats.StreamInfo) bool {
			return info.Config.MaxConsumers == streamMaxConsumers
		})
	})

	t.Run("a cap an operator unset altogether is put back by the keeper", func(t *testing.T) {
		uri, js := consumerCapFixture(t)
		if deployed := deployStreamWithCap(t, js, streamMaxConsumers); deployed != streamMaxConsumers {
			t.Fatalf("the deployed stream's consumer cap = %d, want the %d it was deployed with", deployed, streamMaxConsumers)
		}
		client, err := ConnectOwningStream([]string{uri}, answered(t, WithKeepInterval(testKeepInterval))...)
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)

		unset := deployedStream(t, js).Config
		unset.MaxConsumers = -1
		off, err := js.UpdateStream(&unset)
		if err != nil {
			t.Fatalf("operator unsetting of the cap: %v", err)
		}
		if off.Config.MaxConsumers != -1 {
			t.Fatalf("the stream's consumer cap after the operator unset it = %d, want the -1 this server answers for a stream with no cap", off.Config.MaxConsumers)
		}
		awaitKept(t, js, Stream, "the consumer cap over a stream the operator uncapped", func(info *nats.StreamInfo) bool {
			return info.Config.MaxConsumers == streamMaxConsumers
		})
	})
}

func TestAStartAndTheKeeperLeaveAnUncappedStreamOnAServerThatDoesNotCapIt(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartAnnouncing(t, "2.10.29")
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const unlimited = -1
	if got := deployStreamWithCap(t, js, unlimited); got != unlimited {
		t.Fatalf("fixture reports consumer cap %d, want %d", got, unlimited)
	}
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithKeepInterval(time.Hour))...)
	if err != nil {
		t.Fatalf("start owning the stream: %v", err)
	}
	t.Cleanup(client.Close)
	if got := deployedStream(t, js).Config.MaxConsumers; got != unlimited {
		t.Fatalf("consumer cap after start = %d, want %d", got, unlimited)
	}
	client.keepPass(streamCfg, nil)
	if got := deployedStream(t, js).Config.MaxConsumers; got != unlimited {
		t.Fatalf("consumer cap after the keeper pass = %d, want %d", got, unlimited)
	}
}
