//go:build testhooks

package bus

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// Sever calls the hook a test sets (AfterSeverResetForTest) once it has reset every socket of the
// connection and before it closes the connection: at the hook every socket the dialer handed out
// answers that it is closed (reset), and the connection is not closed yet; once Sever returns, it
// is. The restore AfterSeverResetForTest answers puts back the hook it found. The negative
// controls are a Sever that calls the hook before it resets the sockets, or with the reset not yet
// done, which fails "called its hook before it reset the connection's sockets", and one that calls
// it after the close, which fails "called its hook after it closed the connection".
//
//nolint:paralleltest // it sets the package's sever hook (AfterSeverResetForTest), which every Sever of the process reads.
func TestSeverCallsItsTestHookBetweenTheResetAndTheClose(t *testing.T) {
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect to the test's server: %v", err)
	}
	t.Cleanup(client.Close)
	current := client.severable.Load()
	if current == nil || current.dialer == nil {
		t.Fatal("the client's connection is not severable")
	}
	// The sockets the dialer holds, read before the sever takes them out of its list.
	current.dialer.mu.Lock()
	var sockets []net.Conn
	for _, ref := range current.dialer.open {
		if conn := ref.Value(); conn != nil {
			sockets = append(sockets, conn.socket)
		}
	}
	current.dialer.mu.Unlock()
	if len(sockets) == 0 {
		t.Fatal("the client's dialer holds no socket before the sever")
	}
	found := severResetHook.Load()
	var calls int
	var resetAtHook, closedAtHook bool
	restore := AfterSeverResetForTest(func() {
		calls++
		resetAtHook = true
		for _, socket := range sockets {
			// A zero deadline reads no clock: a socket the sever reset answers that it is closed.
			if !errors.Is(socket.SetDeadline(time.Time{}), net.ErrClosed) {
				resetAtHook = false
			}
		}
		closedAtHook = current.conn.IsClosed()
	})
	client.Sever()
	restore()
	if calls != 1 {
		t.Fatalf("Sever called its hook %d times, want once", calls)
	}
	if !resetAtHook {
		t.Error("Sever called its hook before it reset the connection's sockets")
	}
	if closedAtHook {
		t.Error("Sever called its hook after it closed the connection")
	}
	if !current.conn.IsClosed() {
		t.Error("control: the connection is still open once Sever returned")
	}
	if severResetHook.Load() != found {
		t.Error("the restore AfterSeverResetForTest answered did not put back the hook it found")
	}
}
