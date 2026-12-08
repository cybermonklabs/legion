//go:build natsv2_10_29

// The control of the listener's refusal on the server it refuses, nats-server v2.10.29, which this
// binary links only where packages/envoy/scripts/forced-order.sh builds it against that release:
// //packages/envoy/scripts:forced_order_bus_v2_10_29_test, with the tags natslive and
// natsv2_10_29, since the row takes its server and its helpers from session_consumer_scan_live_test.go.
// No other build compiles the file: on the linked v2.15.1, whose scan sees every filter, the row
// would fail.

package bus

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// The control the refusal leans on: the session consumers stepped past it (sessionConsumersOn) on
// nats-server v2.10.29 lose the session's old-form message stored while it was released, and hand
// over the new-form one alone. The server reads the block by subject (server/sublist.go:1750-1784,
// intersectStree), follows the wildcard notifications.agent.*.<session> and never the literal
// notifications.agent.<session> beside it, so it finds nothing on the old form and moves the
// consumer past it (server/consumer.go:3700-3708, getNextMsg). If this stops failing that way on
// the pinned release, the refusal's reason has to be measured again.
func TestASessionConsumerOnAServerThatSkipsAFilterLosesItsOldFormMessage(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "jetstream {}\n", liveServerArgs, true)
	owner, err := ConnectOwningStream([]string{uri}, WithEnvironment(liveServerEnvironment))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	client, err := Connect([]string{uri}, WithName("envoy-session-consumers"), WithEnvironment(liveServerEnvironment))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	consumers := sessionConsumersOn(client, 0, nil)
	t.Cleanup(consumers.Close)
	version := client.Connection().ConnectedServerVersion()
	if version == "" {
		t.Fatal("the connection reports no server version: this control needs the pinned nats:2.10 image's own, which natsversion refuses")
	}
	if err := natsversion.Refusal(version); err == nil {
		t.Fatalf("the pinned nats:2.10 image reports %s, which natsversion takes; this control needs a server it refuses", version)
	}
	pull, _ := releasedAndRegisteredAgain(t, owner, consumers)
	got := next(t, pull)
	if got.Subject != contracts.AgentSubject("INFRA", scanSession) {
		t.Fatalf("handed over %d on %s first, want the new-form message: the old-form one stored before it is skipped on this server", got.StreamSeq, got.Subject)
	}
}
