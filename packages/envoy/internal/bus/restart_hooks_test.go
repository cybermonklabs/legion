//go:build testhooks

package bus_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPublishWhileReconnectingWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clock := clocktest.New(time.Now())
	waiting := make(chan struct{}, 1)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t,
		bus.WithClock(clock), bus.WithPublishAcknowledgementClock(clock), bus.WithReconnectWait(shortReconnectWait),
		bus.WithReconnectWaitTick(func() {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })
	item := contracts.Envelope{
		EventID:        "evt-publish-across-restart",
		Source:         "github",
		SourceEventID:  "source-publish-across-restart",
		Topic:          "notifications.github.acme.widgets.push.branch.main",
		DedupeKey:      "publish-across-restart",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "publish across a NATS restart",
		TraceID:        "trace-publish-across-restart",
	}
	published := make(chan error, 1)
	go func() { published <- client.Publish(item) }()
	testwait.Receive(t, "the publish to wait for the reconnect", waiting)
	srv.Start(t)
	if err := testwait.Receive(t, "the publish to end once the server is back", published); err != nil {
		t.Fatalf("a JetStream publish during a NATS restart failed: %v", err)
	}
}
