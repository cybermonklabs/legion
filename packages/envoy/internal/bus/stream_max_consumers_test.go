package bus

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// deployedStreamFixtureID is the id the deployed fixture already carries, so a start finds the
// stream identified and the consumer cap is the one setting it has left to write.
const deployedStreamFixtureID = "deployed-stream-fixture"

// deployStreamWithCap creates ENVOY_NOTIFICATIONS on js as a deployment stands before this
// release: this binary's own configuration (streamCfg) with maxConsumers as its cap and an id
// already in its metadata, so nothing but the cap differs from what a start writes. A maxConsumers
// of 0 deploys a stream that sets no cap. It returns the cap the server answers for what it was
// given, which the caller records rather than assumes.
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

// consumerCapFixture is the package's in-process nats-server as a case below reaches it: the
// client URL a start takes, and a JetStream context the writes an operator makes by hand go
// through. A test gets one JetStream account however often it asks for a URL (testnats.URL), so
// both reach the same stream, and each subtest is a test of its own and gets an account with no
// stream in it yet. Each request of the context waits for its answer the span testnats.MaxWait
// reads once, as the context is made, from the time left to the end of a wait on the server's own
// fact, not a span of the fixture's own: the one in-process server answers every request, and on
// a loaded machine later than nats.go's 5 s default. A request that is never answered fails its
// case by name at the end of that span, as the test's other waits do; one sent long after the
// context was made can be ended by go test's own timeout first.
func consumerCapFixture(t *testing.T) (string, nats.JetStreamContext) {
	t.Helper()
	uri := testnats.URL(t)
	return uri, consumerCapContext(t, uri)
}

func consumerCapContext(t *testing.T, uri string) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// The linked NATS server is the clustered hub's release. It caps a stream
// that sets no cap at a default of its own and takes a change of MaxConsumers on
// a stream that already exists. Each case uses its own account and start:
//
//   - a deployed stream carrying no cap is raised to streamMaxConsumers by the start, the
//     transition the hub's own stream needed;
//   - a cap an operator lowered below the compiled one is put back by the keeper, within a period;
//   - a cap the same operator takes off altogether is put back by the keeper too. The cap goes
//     back to the -1 this server answers for a stream that sets none, and only a pass whose read
//     of the server's version makes it one that defaults an unset cap writes 24000 over it; a pass
//     that read it wrongly leaves the stream at -1 and the wait runs out.
//
// Each case drives ConnectOwningStream, a deployed program's own start, so the version the raise
// turns on is the one the start (install) and each keeper pass (keepPass) read off their live
// connection rather than one a test hands in: serverDefaultsAnUnsetCap answering wrongly fails the
// first and the last case here, and ownedStream no longer raising fails all three.
func TestAStartRaisesAnUncappedStreamAndTheKeeperPutsBackACapAnOperatorLoweredOrUnset(t *testing.T) {
	t.Parallel()
	t.Run("a deployed stream with no cap is raised to the compiled cap by the start", func(t *testing.T) {
		uri, js := consumerCapFixture(t)
		if deployed := deployStreamWithCap(t, js, 0); deployed != -1 && deployed != 0 {
			t.Fatalf("the deployed stream's consumer cap = %d, want the -1 or 0 a server answers for a stream deployed without one", deployed)
		}

		// The start runs with no keeper period of its own, so the keeper's first pass is a
		// defaultKeepInterval away, 30 seconds, and the cap read below is the start's own write.
		client, err := ConnectOwningStream([]string{uri})
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)

		if capped := deployedStream(t, js); capped.Config.MaxConsumers != streamMaxConsumers {
			t.Fatalf("the stream's consumer cap after the start = %d, want %d", capped.Config.MaxConsumers, streamMaxConsumers)
		}
	})

	t.Run("a cap an operator lowered is put back by the keeper", func(t *testing.T) {
		uri, js := consumerCapFixture(t)
		if deployed := deployStreamWithCap(t, js, streamMaxConsumers); deployed != streamMaxConsumers {
			t.Fatalf("the deployed stream's consumer cap = %d, want the %d it was deployed with", deployed, streamMaxConsumers)
		}
		client, err := ConnectOwningStream([]string{uri}, WithKeepInterval(testKeepInterval))
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)

		// An operator lowers the cap the deployment carries; the client's keeper raises it back
		// within a period, as it does every other setting this binary owns (keepStream).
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
		client, err := ConnectOwningStream([]string{uri}, WithKeepInterval(testKeepInterval))
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)

		// The operator takes the cap off instead of lowering it, which is the stream this binary
		// raises only where the server caps it itself. The update carries the -1 this server
		// answers for a stream that sets none, so the cap the keeper reads is the one a deployment
		// that never set one leaves, and the pass's own version read is what makes it a cap to
		// raise (keepPass).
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

// The owning listener reconciles the stream before its session consumers check the server
// floor. On 2.10 an unset cap is unlimited, and a change to an existing cap is refused.
func TestTheLegacyServerKeepsAnUnsetCapAndRefusesARaise(t *testing.T) {
	t.Parallel()
	env := WithEnvironment(testnats.SeedOnly(""))
	t.Run("start and keeper leave an unlimited stream alone", func(t *testing.T) {
		uri := testnats.StartLegacyRelease(t).URL
		js := consumerCapContext(t, uri)
		if cap := deployStreamWithCap(t, js, 0); cap != -1 {
			t.Fatalf("the legacy server reports an unset cap as %d, want -1", cap)
		}
		logs := captureLogs()
		client, err := ConnectOwningStream([]string{uri}, env, WithKeepInterval(testKeepInterval), WithLogger(logs.logger))
		if err != nil {
			t.Fatalf("start owning an unlimited stream: %v", err)
		}
		t.Cleanup(client.Close)
		if cap := deployedStream(t, js).Config.MaxConsumers; cap != -1 {
			t.Fatalf("the start changed the consumer cap to %d, want -1", cap)
		}
		heldFor(t, []*Client{client}, js, Stream, "the unlimited consumer cap", 1, func(info *nats.StreamInfo) bool {
			return info.Config.MaxConsumers == -1
		})
		// A refused write leaves the cap unchanged too. Read the keeper's verdict after a
		// complete pass, so a pass that sent an invalid update cannot satisfy the cap check.
		if refusals := logs.recordsWithMsg(t, "envoy nats keeper could not restore the stream"); len(refusals) != 0 {
			t.Fatalf("the keeper tried to restore an unlimited stream: %v", refusals)
		}
	})

	t.Run("start reports why the server refuses a positive cap raise", func(t *testing.T) {
		uri := testnats.StartLegacyRelease(t).URL
		js := consumerCapContext(t, uri)
		const lowerCap = 1000
		if cap := deployStreamWithCap(t, js, lowerCap); cap != lowerCap {
			t.Fatalf("the deployed cap is %d, want %d", cap, lowerCap)
		}
		client, err := ConnectOwningStream([]string{uri}, env)
		if err == nil {
			client.Close()
			t.Fatal("start raised a cap on a server that refuses the update")
		}
		for _, want := range []string{"max_consumers", strconv.Itoa(streamMaxConsumers), streamMaxConsumersFloor, maxConsumersRefusal} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the start's refusal %q does not name %q", err, want)
			}
		}
	})
}
