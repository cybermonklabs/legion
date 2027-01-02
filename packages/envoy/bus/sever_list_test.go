package bus

import (
	"context"
	"net"
	"runtime"
	"testing"
)

func TestASeverableDialersListDoesNotGrowWithEachReconnect(t *testing.T) {
	t.Parallel()
	dialer := newSeverableDialer(func(context.Context, string, string) (net.Conn, error) {
		conn, _ := net.Pipe()
		return conn, nil
	})
	const dials = 16
	for range dials {
		if _, err := dialer.Dial("tcp", "nats.example.test"); err != nil {
			t.Fatalf("dial: %v", err)
		}
		runtime.GC()
	}
	if listed := len(dialer.open); listed > dials/2 {
		t.Errorf("the dialer lists %d connections after %d dials, each of which closed the one before it, want the closed ones gone", listed, dials)
	}
}
