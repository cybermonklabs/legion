//go:build testhooks

package bus_test

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWindowAnswersAnUnacknowledgedPublishOnACurrentConnectionAsNotAcknowledged(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithPublishAcknowledgementClock(clock))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	window := client.WindowUntil(nil)
	if err := <-window.PublishAsync(numberedEnvelope(orderedStreamTopic, 0)); err != nil {
		t.Fatalf("first publish answered %v", err)
	}

	thaw := server.Freeze(t)
	defer thaw()
	answered := window.PublishAsync(numberedEnvelope(orderedStreamTopic, 1))
	deadline := start.Add(5 * time.Second)
	clock.AwaitArmedAt(t, "the publish acknowledgement deadline", deadline)
	select {
	case err := <-answered:
		t.Fatalf("an unacknowledged publish answered before its deadline: %v", err)
	default:
	}
	clock.Set(deadline)
	if err := testwait.Receive(t, "the publish to be answered", answered); !errors.Is(err, bus.ErrNotAcknowledged) || !errors.Is(err, natsgo.ErrAsyncPublishTimeout) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("a publish never acknowledged on a current connection answered %v, want ErrNotAcknowledged wrapping nats.ErrAsyncPublishTimeout, not ErrUnavailable", err)
	}
	if !client.Connected() {
		t.Fatal("the client lost its connection while frozen; the test proves nothing about a current one")
	}
}
