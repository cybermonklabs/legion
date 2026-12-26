package bus

import (
	"net"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A Connect with WithOneConnectTry dials a server that closes every dial once and answers that dial's
// error with no wait after it: the dial clock, on which a further try would wait, never moves.
func TestAConnectOfOneTryDialsOnceAndWaitsForNothing(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dials := make(chan struct{}, connectTries+1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dials <- struct{}{}
			_ = conn.Close()
		}
	}()
	url := "nats://" + listener.Addr().(*net.TCPAddr).String()
	returned := make(chan error, 1)
	go func() {
		client, err := Connect([]string{url}, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithDialClock(clocktest.New(time.Now())), WithOneConnectTry())
		if err == nil {
			client.Close()
		}
		returned <- err
	}()
	testwait.Receive(t, "the connect's dial", dials)
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("a Connect of a server that closes every dial connected")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("5 s after its one dial failed the connect has not returned, so it waits to try again")
	}
	if n := len(dials); n != 0 {
		t.Errorf("the connect dialled %d times more after its first dial, want no more", n)
	}
}
