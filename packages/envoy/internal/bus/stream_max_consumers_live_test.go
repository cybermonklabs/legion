//go:build natslive

// The cases of the consumer cap on the servers the hubs run and on a server older than the ones
// this binary takes. packages/envoy/go.mod links nats-server v2.15.1, the server every in-process
// test of this package runs, and a 2.15 release as the hubs run: the raise of an uncapped stream,
// the keeper's restore of a cap an operator lowered or unset and the version read each pass makes
// are therefore proved in process
// (TestAStartRaisesAnUncappedStreamAndTheKeeperPutsBackACapAnOperatorLoweredOrUnset). The hub
// half below runs them again on the server the clustered hub runs, v2.15.3, which the issue's
// c-hub-reconcile check names: packages/envoy/scripts/forced-order.sh builds this package against
// that release in //packages/envoy/scripts:forced_order_bus_v2_15_3_test, and the half runs on the
// linked v2.15.1 in this package's own target. The older server is nats-server v2.10.29: older
// than 2.15, it caps no stream that sets no cap, and this binary, which reads that from the
// version the server reports (serverDefaultsAnUnsetCap), leaves such a stream alone there; the
// "2.10" half proves it on the linked server announcing v2.10.29 (testnats.Announcing). Older than
// streamMaxConsumersFloor, v2.10.29 also refuses every update that changes MaxConsumers on a
// stream that already exists (maxConsumersRefusal), which only that release's own code shows:
// stream_max_consumers_v2_10_29_test.go proves it in the build forced-order.sh makes against it.
//
// The file sits behind the natslive tag, and the envoy-go CI job runs the tests that tag adds to
// this package, their names read off the source by .github/scripts/go-tagged-tests.sh
// (.github/workflows/ci-job-envoy-go.yaml, "Test the natslive rows on the linked server").

package bus

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// liveServerArgs are the JetStream arguments the VM hub (gcp:NatsHub) runs nats-server with,
// without its monitor port; the rig keeps each server's store under its own directory in place of
// /data (testnats.StartConfig).
var liveServerArgs = []string{"-js", "--store_dir", "/data"}

// liveServerEnvironment is the environment the starts below read (WithEnvironment): the opt-in to
// a NATS server that is not this machine's, and nothing else, as a start against a hub's server
// takes it (LocalNATSURL, refuseRemoteNATS). Handing the environment also keeps a NATS_NKEY_SEED
// the run happens to hold out of a connect to a server that wants no credential.
func liveServerEnvironment(key string) (string, bool) {
	if key == AllowRemoteEnvVar {
		return "1", true
	}
	return "", false
}

// liveServerJetStream starts a server whose one nkey user is also its no_auth_user, with options
// (testnats.Announcing), connects to it and answers its JetStream context. The connection is
// closed when the test ends.
func liveServerJetStream(t *testing.T, options ...testnats.StartOption) (string, nats.JetStreamContext) {
	t.Helper()
	_, public := testnats.User(t)
	config := fmt.Sprintf("authorization {\n  users: [ { nkey: %q } ]\n}\nno_auth_user: %q\n", public, public)
	_, uri := testnats.StartConfig(t, config, liveServerArgs, true, options...)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return uri, js
}

// What a stream carrying no consumer cap means is the server's, and this test puts both answers
// to a server. On the servers the hubs run, nats-server 2.15.1 and 2.15.3, such a stream is
// capped at the server's own default of 1000, so this binary raises it to the cap it compiles
// (streamMaxConsumers); on nats-server 2.10 the same stream has no limit at all, so the binary
// leaves it exactly as it is. The gate between the two is serverDefaultsAnUnsetCap, read from the
// version the connected server answers, and each case below says which direction of that read it
// fails on:
//
//   - on "hub", the start's raise and the keeper's raise of a cap an operator lowered to a
//     positive value prove the raise and the keeper's period, and no more: a positive cap below
//     the compiled one is raised whatever the gate answers;
//   - on "hub", the keeper's raise of a cap the same operator then takes off altogether proves
//     the gate's yes, and the keeper's own version read (keepPass) with it. The cap goes back to
//     the -1 this server answers for a stream that sets none, and only a pass whose read makes
//     2.15.1 a server that defaults an unset cap writes 24000 over it; a pass that read it
//     wrongly leaves the stream at -1 and the wait runs out;
//   - "2.10"/"a stream with no cap is left exactly as it is" proves the gate's no, in both
//     halves of the pass, on a server that reports v2.10.29 (testnats.Announcing): the gate reads
//     nothing but that version, and the case creates no bucket, whose create is gated on the
//     version too. The cap stays as it was deployed, and the keeper logged no refusal while its
//     periods ran: a pass that wrongly sent this server a raise would have it taken by the linked
//     server underneath, which leaves the cap at 24000 and fails the first assertion; on a
//     v2.10.29 it is refused, which leaves the cap at -1 for the first assertion to pass as well
//     and is the only reason the second assertion exists, since that refusal reaches nothing but
//     `envoy nats keeper could not restore the stream` at WARN.
//
// The refusal of a deployed cap below the compiled one needs v2.10.29's own code, so it is
// TestADeployedCapBelowTheCompiledOneIsRaisedAndTheOlderServerRefusesIt
// (stream_max_consumers_v2_10_29_test.go). The module links nats-server v2.15.1, so the "hub"
// cases above are each proved in process as well
// (TestAStartRaisesAnUncappedStreamAndTheKeeperPutsBackACapAnOperatorLoweredOrUnset); they stay
// here because //packages/envoy/scripts:forced_order_bus_v2_15_3_test runs them on the release the
// clustered hub runs (nats-server 2.15.3), the one the deployment reconciles its stream on.
func TestAnUncappedStreamIsCappedOnTheHubsServerAndLeftAloneOnTheOlderOne(t *testing.T) {
	t.Parallel()
	t.Run("hub", func(t *testing.T) {
		uri, js := liveServerJetStream(t)
		if deployed := deployStreamWithCap(t, js, 0); deployed != -1 && deployed != 0 {
			t.Fatalf("the deployed stream's consumer cap = %d, want the -1 or 0 a server answers for a stream deployed without one", deployed)
		}

		client, err := ConnectOwningStream([]string{uri}, WithEnvironment(liveServerEnvironment), WithKeepInterval(testKeepInterval))
		if err != nil {
			t.Fatalf("start owning the stream: %v", err)
		}
		t.Cleanup(client.Close)

		capped, err := js.StreamInfo(Stream)
		if err != nil {
			t.Fatalf("read the stream after the start: %v", err)
		}
		if capped.Config.MaxConsumers != streamMaxConsumers {
			t.Fatalf("the stream's consumer cap after the start = %d, want %d", capped.Config.MaxConsumers, streamMaxConsumers)
		}

		// An operator lowers the cap the start wrote; the client's keeper raises it back
		// within a period, as it does every other setting this binary owns (keepStream).
		lowered := capped.Config
		lowered.MaxConsumers = streamMaxConsumers / 2
		if _, err := js.UpdateStream(&lowered); err != nil {
			t.Fatalf("operator lowering of the cap: %v", err)
		}
		raised := awaitKept(t, js, Stream, "the consumer cap", func(info *nats.StreamInfo) bool {
			return info.Config.MaxConsumers == streamMaxConsumers
		})

		// The same operator now takes the cap off instead of lowering it, which is the stream
		// this binary raises only where the server caps it itself. This server takes a -1 and a
		// 0 alike and answers -1 for both, normalising the 0 as it reads the update
		// (server/stream.go:1992 in v2.15.1), so the update carries the -1 it answers, and the
		// value the keeper reads back is the one a deployment that never set a cap leaves.
		unset := raised.Config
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

	t.Run("2.10", func(t *testing.T) {
		t.Run("a stream with no cap is left exactly as it is", func(t *testing.T) {
			// The client's logger, so every keeper pass of this subtest logs into it.
			logs := captureLogs()
			uri, js := liveServerJetStream(t, testnats.Announcing("2.10.29"))
			deployed := deployStreamWithCap(t, js, 0)
			if deployed != -1 && deployed != 0 {
				t.Fatalf("the deployed stream's consumer cap = %d, want the -1 or 0 a server answers for a stream deployed without one", deployed)
			}

			client, err := ConnectOwningStream([]string{uri}, WithEnvironment(liveServerEnvironment), WithKeepInterval(testKeepInterval), WithLogger(logs.logger))
			if err != nil {
				t.Fatalf("the start against a stream with no cap on a server that caps none: %v, want no update and no refusal", err)
			}
			t.Cleanup(client.Close)

			heldFor(t, []*Client{client}, js, Stream, "the consumer cap", 6, func(info *nats.StreamInfo) bool {
				return info.Config.MaxConsumers == deployed
			})
			// The cap above is unchanged whether the keeper sent nothing or sent a raise this
			// server refused, and a refusal reaches no caller: the pass logs it and the next
			// period tries again (keepPass). So the passes that just ran are read for it here.
			if refusals := logs.recordsWithMsg(t, "envoy nats keeper could not restore the stream"); len(refusals) != 0 {
				t.Fatalf("the keeper logged %v, want no pass that sent this server a cap change it refuses", refusals)
			}
		})
	})
}
