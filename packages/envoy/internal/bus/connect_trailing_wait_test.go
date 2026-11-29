package bus

import (
	"fmt"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A connect that no server answers dials connectTries times and waits connectRetryWait after each
// dial that fails, the last one included, before it returns the last dial's error: every caller of
// Connect, ConnectOwningStream without a credential wait, Dial and a client's recovery keeps that
// start as it was before the listener's credential wait came in. The server here accepts each dial,
// records it and closes it at once, so each dial fails as soon as it is made.
//
// The connect is Dial's (connect), whose waits run on the dialling client's clock, here a fake the
// row moves. After each failed dial, the last one included, the connect arms a wait of exactly
// connectRetryWait, and while the fake stands just before that wait's end the wait is still
// pending, no further dial has been recorded and the connect has not returned; the next dial, or
// after the last one the connect's error, comes only once the fake reaches it. A connect that
// dropped the wait after its last dial returns while the fake stands before that wait, and the row
// fails.
func TestAConnectThatFailsEveryTryWaitsAfterItsLastAsBefore(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	// Each dial is recorded before its connection is closed, so before the connect sees that dial
	// fail and arms the wait after it. The buffer holds one dial more than the connect may make, so
	// an extra one is recorded rather than held at the accept.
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

	start := time.Now()
	fake := clocktest.New(start)
	returned := errorOf(func() error {
		conn, err := connect(slog.Default(), "trailing-wait-test", []string{url}, nil, nil, fake, nil, nil, nil, nil, nil)
		if err == nil {
			conn.Close()
		}
		return err
	})
	for try := 1; try <= connectTries; try++ {
		testwait.Receive(t, fmt.Sprintf("dial %d of the connect", try), dials)
		end := start.Add(time.Duration(try) * connectRetryWait)
		standJustBefore(t, fake, end, fmt.Sprintf("the wait after dial %d", try))
		requireNothingYet(t, dials, fmt.Sprintf("dial %d", try+1))
		requireNothingYet(t, returned, fmt.Sprintf("the connect's return after dial %d", try))
		fake.Set(end)
	}
	if err := testwait.Receive(t, "the connect to return once the wait after its last dial ended", returned); err == nil {
		t.Fatal("a connect to a server that closes every dial connected")
	}
	// Every dial was recorded before the connect returned, so a dial past connectTries is here now.
	select {
	case <-dials:
		t.Fatalf("the connect dialled more than %d times", connectTries)
	default:
	}
}
