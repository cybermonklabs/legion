package bus

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestACountedConnectionEventReadsTheReconnectCountWithTheClientsLockFree(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	release := hold.HoldWriteLock(t, conn)
	ids := make(chan uint64, 1)
	counted := make(chan struct{})
	go func() {
		ids <- goroutinetest.ID()
		client.countConnectionEvent(conn)
		close(counted)
	}()
	counting := testwait.Receive(t, "the count's goroutine to start", ids)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", counting)
	testwait.Until(t, "the count to wait for nats.go's lock as it reads the reconnect count (nats.Conn.Stats)", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*Conn).Stats(") {
				return trace, true
			}
		}
		return "the count's goroutine is not waiting for a lock in nats.Conn.Stats", false
	})
	testwait.Returns(t, "the client's Connection to answer while the count waits for nats.go's lock: a count that reads the reconnect count with the client's lock held keeps Connection waiting until nats.go's lock is let go", func() {
		client.Connection()
	})
	testnats.RequireLockHeld(t, conn)
	release()
	testwait.Receive(t, "the count to return once nats.go's lock was let go", counted)
}
