package bus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestCloseConnectionClosesWhileTheClientsLockIsHeld: a start's exit closes the connection even
// while another goroutine holds the client's lock. It fails where CloseConnection takes that lock.
func TestCloseConnectionClosesWhileTheClientsLockIsHeld(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	client.mu.Lock()
	defer client.mu.Unlock()
	testwait.Returns(t, "CloseConnection to return while the client's lock is held", client.CloseConnection)
	if !client.Conn.IsClosed() {
		t.Fatal("CloseConnection returned with the connection still open")
	}
}
