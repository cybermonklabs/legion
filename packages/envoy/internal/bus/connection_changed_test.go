package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAPublishWaitingForAReconnectWhoseEventIsDelayedStillReturns(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := Connect([]string{url}, answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	client.publishBoundClock = movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client.mu.Lock()
	conn := client.Conn
	client.mu.Unlock()
	release := make(chan struct{})
	disconnected := conn.Opts.DisconnectedErrCB
	conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
		<-release
		disconnected(nc, err)
	})
	t.Cleanup(func() { close(release) })

	server.Stop(t)
	testwait.Until(t, "the connection to read its outage once its server stopped (the last read is its status)", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status != nats.CONNECTED
	})
	reconnected := conn.StatusChanged(nats.CONNECTED)
	published := make(chan error, 1)
	go func() {
		item := contracts.Envelope{EventID: "evt-reconnect-delayed", Topic: "notifications.role.reconnect-delayed"}
		published <- client.PublishCoreContext(context.Background(), item.Topic, item)
	}()
	server.Start(t)

	testwait.Receive(t, "the client to reconnect once its server started again", reconnected)
	reconnectedAt := time.Now()
	if err := testwait.Receive(t, "the publish waiting through the reconnect whose event was held to return", published); err != nil {
		t.Fatalf("the publish waiting through the reconnect answered %v, want nil", err)
	}
	if lag := time.Since(reconnectedAt); lag > reconnectRecheck+500*time.Millisecond {
		t.Fatalf("the publish returned %s after the reconnect, want within %s", lag, reconnectRecheck+500*time.Millisecond)
	}
}
