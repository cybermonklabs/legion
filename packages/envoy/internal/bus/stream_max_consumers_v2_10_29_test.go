//go:build natsv2_10_29

// The consumer cap's refusal on a server older than streamMaxConsumersFloor, nats-server
// v2.10.29, which this binary links only where packages/envoy/scripts/forced-order.sh builds it
// against that release: //packages/envoy/scripts:forced_order_bus_v2_10_29_test, with the tags
// natslive and natsv2_10_29, since the row takes its server from stream_max_consumers_live_test.go.
// No other build compiles the file: the linked v2.15.1 takes the change this row needs refused.

package bus

import (
	"strconv"
	"strings"
	"testing"
)

// olderServerDeployedCap is the cap the stream carries where a test wants a start to raise one
// rather than leave it: 1000, the number the hub's own uncapped stream behaved as, and below the
// cap this binary compiles, so a start raises it and a server before streamMaxConsumersFloor
// refuses that raise.
const olderServerDeployedCap = 1000

// A deployed cap below the compiled one does bind the stream's consumers on every server, so the
// start raises it, the server before streamMaxConsumersFloor refuses the update, and the refusal
// names the field, the cap asked for, the first server that can take the change
// (refusedSettings) and the server's own words, so an operator reading it knows both what was
// refused and what takes it. It is the refusal half of
// TestAnUncappedStreamIsCappedOnTheHubsServerAndLeftAloneOnTheOlderOne, which runs on the servers
// this binary takes.
func TestADeployedCapBelowTheCompiledOneIsRaisedAndTheOlderServerRefusesIt(t *testing.T) {
	t.Parallel()
	uri, js := liveServerJetStream(t)
	if deployed := deployStreamWithCap(t, js, olderServerDeployedCap); deployed != olderServerDeployedCap {
		t.Fatalf("the deployed stream's consumer cap = %d, want the %d it was deployed with", deployed, olderServerDeployedCap)
	}

	client, err := ConnectOwningStream([]string{uri}, WithEnvironment(liveServerEnvironment), WithKeepInterval(testKeepInterval))
	if err == nil {
		client.Close()
		t.Fatal("the start raised the cap on a server that cannot take the change, want a refusal")
	}
	// The first three names are the bus's own (refusedSettings) and the fourth is the
	// server's own words, which the bus writes nowhere itself. The floor is written only
	// where maxConsumersRefused holds, the predicate the production path reads, so a
	// refusal naming it is that refusal and no other answer this server happened to give:
	// asserting the floor asserts the predicate, and the test checks it no second time.
	for _, want := range []string{"max_consumers", strconv.Itoa(streamMaxConsumers), streamMaxConsumersFloor, maxConsumersRefusal} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the start's refusal %q does not name %q", err, want)
		}
	}
}
