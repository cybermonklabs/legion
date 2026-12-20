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

// A core publish whose flush a drop of its running client's connection failed answers the loss of
// that connection (bus.ErrRequestLostWithConnection), sent, and not nats.go's
// nats.ErrConnectionClosed, which its caller reads as lasting: nats.go clears every pending flush
// with that error when it reports the connection reconnecting, and the publish before the flush was
// written, so the server may hold it (PublishCoreContext, lostIfClosed). The hold withholds the PONG
// of the publish's flush (HoldFlush), so the publish waits in that flush, then drops the connection
// and refuses every reconnect (Cut). Once the publish has answered, the hold lets the connection
// back, and Reconnected matches the answer once the client is connected again. Every wait is the
// test's own deadline (testwait).
//
// The negative control is PublishCoreContext answering publishConfirmed's error as it is: the
// publish answers `bus: flush publish to "<subject>": nats: connection closed`, and the row fails at
// its first check.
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
	// nats.go's own status, which Reconnected waits for: client.Connected's flag moves only once the
	// reconnect's callback has run, after nats.go reads the connection connected.
	if !client.Connection().IsConnected() {
		t.Fatal("Reconnected answered true and the client is not connected")
	}
}
