package bus_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestARecoveryStoppedMidDialInstallsNothingAndLogsNoError(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	relay := startRelayProxy(t, uri)
	clientLogs := captureBusLogs()
	const name = "recovery-stopped-mid-dial"
	client, err := bus.ConnectOwningStream([]string{relay.url()}, bus.Answered(t, bus.WithName(name), bus.WithLogger(clientLogs.logger))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := clientLogs.fromHere()

	relay.hold()
	client.Conn.Close()
	testwait.Receive(t, "the recovery to dial", relay.held)
	_ = client.Drain(5 * time.Second)
	relay.open()

	waitFor(t, "the connection the abandoned dial made to be closed or installed, and the stopped recovery to end", func() bool {
		if client.Connected() {
			return true
		}
		return logs.count(name, "envoy nats connection closed") >= 2 &&
			logs.count(name, "envoy nats recovery cancelled") > 0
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
