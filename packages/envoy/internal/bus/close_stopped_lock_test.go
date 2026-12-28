package bus

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAStoppedClientsReconnectCallbackLetsItsLockGoBeforeItReadsTheReconnectCount(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	release := hold.HoldWriteLock(t, conn)
	ids := make(chan uint64, 1)
	returned := make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		client.closeStopped(conn)
		close(returned)
	}()
	id := testwait.Receive(t, "closeStopped's goroutine to start", ids)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", id)
	testwait.Until(t, "closeStopped to wait for nats.go's connection lock in Stats as it reads the reconnect count", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*Conn).Stats(") {
				return trace, true
			}
		}
		return "closeStopped's goroutine is not waiting for a lock in nats.Conn.Stats", false
	})
	var got *nats.Conn
	testwait.Returns(t, "client.Connection to return (the client's lock stayed taken while closeStopped waited for nats.go's connection lock)", func() {
		got = client.Connection()
	})
	if got != conn {
		t.Fatalf("client.Connection() returned %p while closeStopped waited in Stats, want %p", got, conn)
	}
	testnats.RequireLockHeld(t, conn)
	release()
	testwait.Receive(t, "closeStopped to return once the row let nats.go's connection lock go", returned)
}
