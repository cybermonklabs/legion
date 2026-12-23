package bus_test

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACorePublishWhoseFlushADropFailedIsLostOnARunningClient(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.Connect([]string{hold.URL()}, bus.Answered(t, bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))))...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	const subject = "envoy.closelost.core"
	flush := hold.HoldFlush(subject)
	answers := make(chan error, 1)
	go func() {
		answers <- client.PublishCoreContext(testwait.Context(t), subject, contracts.Envelope{EventID: "evt-close-lost-core", Topic: subject})
	}()
	testwait.Receive(t, "the hold to withhold the PONG of the core publish's flush", flush.Withheld())
	hold.Cut()
	got := testwait.Receive(t, "the answer of the core publish whose flush the drop failed", answers)
	hold.Restore()
	if !errors.Is(got, bus.ErrRequestLostWithConnection) || errors.Is(got, natsgo.ErrConnectionClosed) {
		t.Fatalf("a core publish whose flush the drop failed answered %v, want ErrRequestLostWithConnection and not nats.ErrConnectionClosed", got)
	}
	if !bus.Reconnected(testwait.Context(t), got) {
		t.Fatalf("Reconnected did not match %v once the hold let the connection back", got)
	}
	if !client.Connection().IsConnected() {
		t.Fatal("Reconnected answered true and the client is not connected")
	}
}
