package bus_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The client's connect timeout is longer than the test, so only the stop can end the dial.
//
// If this test fails because it is brittle, delete it.
func TestARecoveryStoppedMidDialInstallsNothingAndLogsNoError(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	clientLogs := captureBusLogs()
	const name = "recovery-stopped-mid-dial"
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithName(name), bus.WithLogger(clientLogs.logger), bus.WithCredential(nats.Timeout(time.Hour), nil))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := clientLogs.fromHere()

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	dialled := relay.newestClient()
	ended := make(chan error, 1)
	go func() {
		_, err := dialled.Read(make([]byte, 1))
		ended <- err
	}()
	_ = client.Drain(5 * time.Second)

	if err := testwait.Receive(t, "the connection the stopped recovery was making to end", ended); err == nil {
		t.Fatal("the stopped recovery went on with the connection it was making")
	}
	waitFor(t, "the stopped recovery to log its cancellation", func() bool {
		return logs.count(name, "envoy nats recovery cancelled") > 0
	})

	if client.Connected() {
		t.Fatal("the recovery installed the connection it dialled after Drain stopped the client")
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a recovery stopped by Drain logged an error: %s", line)
	}
}

// If this test fails because it is brittle, delete it.
func TestARecoveryDiallingALostServerEndsAtTheStop(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	clientLogs := captureBusLogs()
	const name = "recovery-dialling-a-lost-server"
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithName(name), bus.WithLogger(clientLogs.logger))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := clientLogs.fromHere()

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	client.Close()

	waitFor(t, "the recovery to log its cancellation or an error, or to dial again", func() bool {
		return len(relay.held) > 0 || logs.errorLine() != "" ||
			logs.count(name, "envoy nats recovery cancelled") > 0
	})
	if dials := len(relay.held); dials > 0 {
		t.Fatalf("the recovery dialled %d more times after Close stopped the client", dials)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a recovery stopped by Close logged an error: %s", line)
	}
}

// The client's connect timeout is longer than the test, so only the stop can end the dials.
func TestACoreSubscribeDiallingALostServerEndsAtTheStop(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithName("core-subscribe-stopped-mid-dial"), bus.WithCredential(nats.Timeout(time.Hour), nil))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	subscribed := make(chan error, 1)
	go func() {
		_, err := client.SubscribeCore("notifications.agent.stopped", func(*nats.Msg) {})
		subscribed <- err
	}()
	testwait.Receive(t, "the subscribe to dial", relay.held)
	client.Close()

	if err := testwait.Receive(t, "the subscribe to end with its client", subscribed); err == nil {
		t.Fatal("a stopped client subscribed")
	}
}
