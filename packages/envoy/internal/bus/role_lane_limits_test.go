package bus

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role lane owns one receive channel and bounded FIFO across initial bind and
// connection replacement, enforces its message/byte limits while a callback holds
// its slot, and leaves ordinary SubscribeCore handles on nats.go's native callback
// API with default pending limits.
func TestRoleLaneSubscriptionCarriesTheLanesPendingLimits(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	entered, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	var once sync.Once
	heard := make(chan string, 16)
	lane, _, err := ConnectRoleLane([]string{uri}, "example-machine", func(msg *nats.Msg) {
		heard <- string(msg.Data)
		once.Do(func() {
			close(entered)
			<-release
		})
	}, clientOption(func(opts *connectOpts) {
		opts.roleQueue.messages = 3
		opts.roleQueue.bytes = RoleLanePendingBytes
	}))
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	// Registered after the lane's close, so it runs first: the held callback is released before
	// the lane's client is closed.
	t.Cleanup(let)

	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	const topic = contracts.RoleTopicPrefix + "limits-behavior"
	for i := range 4 {
		if err := publisher.Publish(topic, []byte(fmt.Sprint(i))); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush publishes: %v", err)
	}
	testwait.Receive(t, "the first role message to block in its callback", entered)
	testwait.Eventually(t, "the owned queue to accept 3 and refuse the 4th", func() bool {
		return lane.RoleLaneQueueReceived() == 4
	})
	if refusals := lane.RoleLaneQueueRefusals(); refusals != 1 {
		t.Fatalf("owned queue refusals = %d, want 1 at the injected message boundary", refusals)
	}

	// Replacing the underlying connection keeps the same logical queue and FIFO contents.
	before := lane.Connection()
	before.Close()
	testwait.Eventually(t, "the role lane to rebind on a replacement connection", func() bool {
		return lane.Connection() != before && lane.Connected() && lane.CoreSubOK()
	})
	if err := lane.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush replacement role lane: %v", err)
	}
	let()
	// The queue charges a running callback until it leaves, so the marker is published only once
	// the third retained callback has run: with one worker, the first two have left by then, and
	// with capacity 3 the one callback still charged cannot refuse the marker.
	var got []string
	for len(got) < 3 {
		got = append(got, testwait.Receive(t, "the retained FIFO deliveries across replacement", heard))
	}
	if want := []string{"0", "1", "2"}; !slices.Equal(got, want) {
		t.Fatalf("role lane delivered %q across replacement, want %q", got, want)
	}
	if err := publisher.Publish(topic, []byte("marker")); err != nil {
		t.Fatalf("publish marker: %v", err)
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush marker: %v", err)
	}
	if value := testwait.Receive(t, "the marker after the retained FIFO deliveries", heard); value != "marker" {
		t.Fatalf("role lane delivered %q after the retained FIFO deliveries, want the marker", value)
	}
	if refusals := lane.RoleLaneQueueRefusals(); refusals != 1 {
		t.Fatalf("owned queue refusals = %d after the marker, want the 1 at the injected message boundary", refusals)
	}

	// Ordinary core subscriptions retain nats.go's callback handle and native pending limits.
	client, err := Connect([]string{uri})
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
	if drain := client.BeginRoleLaneDrain(time.Second); func() bool { _, measured := drain.Untaken(); return measured }() {
		t.Fatal("an ordinary client without a role lane reported a measured role drain")
	}
}
