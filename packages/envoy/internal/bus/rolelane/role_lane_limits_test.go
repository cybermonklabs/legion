package rolelane

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/nats-io/nats.go"
)

// The role lane's subscription carries the lane's pending limits, as it holds it after connecting
// and as a restore binds it again on a connection dialled to replace a closed one, so nats.go
// queues a role message rather than dropping it however far behind the handler falls, and the
// buffer it may grow to is still bounded. A subscription SubscribeCore makes keeps nats.go's
// defaults.
func TestRoleLaneSubscriptionCarriesTheLanesPendingLimits(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	lane, _, err := ConnectRoleLane([]string{uri}, "example-machine", func(*nats.Msg) {})
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)

	held, rebound, err := bus.CorePendingLimitsForTest(lane)
	if err != nil {
		t.Fatalf("read the role lane's pending limits: %v", err)
	}
	want := [2]int{RoleLanePendingMsgs, RoleLanePendingBytes}
	if held != want {
		t.Fatalf("the role lane's pending limits = %d messages, %d bytes; want %d and %d", held[0], held[1], RoleLanePendingMsgs, RoleLanePendingBytes)
	}
	if rebound != want {
		t.Fatalf("the role lane bound again has pending limits %d messages, %d bytes; want %d and %d", rebound[0], rebound[1], RoleLanePendingMsgs, RoleLanePendingBytes)
	}

	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	plain, err := client.SubscribeCore("notifications.team.plain", func(*nats.Msg) {})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if messages, bytes, err := plain.PendingLimits(); err != nil || messages != nats.DefaultSubPendingMsgsLimit || bytes != nats.DefaultSubPendingBytesLimit {
		t.Fatalf("a plain core subscription's pending limits = %d messages, %d bytes (%v); want nats.go's defaults", messages, bytes, err)
	}
}
