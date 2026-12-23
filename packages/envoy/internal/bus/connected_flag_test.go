package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A late event of a connection the client has replaced moves nothing: the flag follows the
// connection installed after it.
func TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement(t *testing.T) {
	t.Parallel()
	old, replacement := downConnection(t), downConnection(t)
	c := &Client{name: t.Name()}
	t.Cleanup(func() { forgetClient(c) })
	if err := c.install(old, false, true); err != nil {
		t.Fatalf("install the first connection: %v", err)
	}
	if err := c.install(replacement, false, true); err != nil {
		t.Fatalf("install the replacement: %v", err)
	}
	c.noteConnection(old, false)
	if c.ConnectedConn() != replacement {
		t.Fatal("a late disconnect of the replaced connection cleared the flag its replacement set")
	}
	c.noteConnection(old, true)
	c.noteConnection(replacement, false)
	if c.Connected() {
		t.Fatal("a late connect of the replaced connection set the flag after its replacement dropped")
	}
}

// downConnection returns a connection to a server that has stopped, which nats.go is trying to
// reconnect and does not report connected. It carries none of the client's callbacks, so only the
// test's own calls report its events.
func downConnection(t *testing.T) *nats.Conn {
	t.Helper()
	server, uri := testnats.Start(t)
	nc, err := nats.Connect(uri, nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	server.Stop(t)
	deadline := time.Now().Add(10 * time.Second)
	for nc.IsConnected() {
		if time.Now().After(deadline) {
			t.Fatal("the connection still reads connected 10s after its server stopped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nc
}
