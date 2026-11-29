package bus

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A connect that no server answers dials connectTries times and waits connectRetryWait after each
// dial that fails, the last one included, before it returns the last dial's error: every caller of
// Connect, ConnectOwningStream without a credential wait, Dial and a client's recovery keeps that
// start as it was before the listener's credential wait came in. The server here accepts each dial,
// records it and closes it at once, so each dial fails as soon as it is made.
//
// The connect is Dial's, and the constructor's start (Connect, startClient), each given a fake as
// its clock (WithClock) and an environment that names nothing, so it dials directly with no
// credential. After each failed dial, the last one included, the connect arms a wait of exactly
// connectRetryWait on that fake, and while the fake stands just before that wait's end the wait is
// still pending, no further dial has been recorded and the call has not returned; the next dial, or
// after the last one the call's error, comes only once the fake reaches it. A connect that dropped
// the wait after its last dial returns while the fake stands before that wait, and one that waited on
// the wall clock never arms the wait on the fake, and the row fails.
func TestAConnectThatFailsEveryTryWaitsAfterItsLastAsBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		connect func(t *testing.T, url string, fake *clocktest.Fake) error
	}{
		{"Dial", func(t *testing.T, url string, fake *clocktest.Fake) error {
			conn, err := Dial(t.Name(), []string{url}, lookupOf(nil), WithClock(fake))
			if err == nil {
				conn.Close()
			}
			return err
		}},
		{"Connect", func(t *testing.T, url string, fake *clocktest.Fake) error {
			client, err := Connect([]string{url}, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithClock(fake))
			if err == nil {
				client.Close()
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			// Each dial is recorded before its connection is closed, so before the connect sees that
			// dial fail and arms the wait after it. The buffer holds one dial more than the connect
			// may make, so an extra one is recorded rather than held at the accept.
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
			returned := runCall(func() (struct{}, error) { return struct{}{}, row.connect(t, url, fake) })
			for try := 1; try <= connectTries; try++ {
				testwait.Receive(t, fmt.Sprintf("dial %d of the connect", try), dials)
				end := start.Add(time.Duration(try) * connectRetryWait)
				standJustBefore(t, fake, end, fmt.Sprintf("the wait after dial %d", try))
				requireNothingYet(t, dials, fmt.Sprintf("dial %d", try+1))
				requireNothingYet(t, returned.done, fmt.Sprintf("%s's return after dial %d", row.name, try))
				fake.Set(end)
			}
			if _, err := returned.await(t, row.name+" to return once the wait after its last dial ended"); err == nil {
				t.Fatalf("a %s of a server that closes every dial connected", row.name)
			}
			// Every dial was recorded before the connect returned, so a dial past connectTries is
			// here now.
			select {
			case <-dials:
				t.Fatalf("the connect dialled more than %d times", connectTries)
			default:
			}
		})
	}
}

// A foreground client whose own clock (WithClock) the row holds still makes the retry after a
// failed first dial, and its constructor returns the client the next dial connected: the wait
// between connect tries is not on that clock. A row holds WithClock on a fake to hold a timer of its
// own, such as the life check's period, and a first dial that a loaded machine fails would
// otherwise leave its constructor waiting connectRetryWait on that fake for good. The row's
// listener closes the first dial and relays every later one to an account of the row's own on the
// shared server; it waits through testwait for the constructor's return.
func TestAClientWhoseClockIsHeldStillRetriesAFailedFirstDial(t *testing.T) {
	t.Parallel()
	server, err := url.Parse(testnats.URL(t))
	if err != nil {
		t.Fatalf("read the test server's URL: %v", err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dials := make(chan struct{}, connectTries+1)
	go func() {
		for first := true; ; first = false {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dials <- struct{}{}
			if first {
				_ = conn.Close()
				continue
			}
			go relayTo(conn, server.Host)
		}
	}()
	relayed := *server
	relayed.Host = listener.Addr().String()

	returned := runCall(func() (*Client, error) {
		return Connect([]string{relayed.String()}, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithClock(clocktest.Held()))
	})
	client, err := returned.await(t, "the constructor to retry its failed first dial while the row holds the client's clock (WithClock), and return the client its second dial connected")
	if err != nil {
		t.Fatalf("connect through a listener that closes only the first dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connection().IsConnected() {
		t.Fatal("the constructor returned a client whose connection is not connected")
	}
	if got := len(dials); got != 2 {
		t.Fatalf("the constructor dialled %d times, want 2: one closed, one connected", got)
	}
}

// relayTo carries conn to the server at host and back until either side closes, then closes both.
func relayTo(conn net.Conn, host string) {
	defer conn.Close()
	upstream, err := net.Dial("tcp", host)
	if err != nil {
		return
	}
	defer upstream.Close()
	go func() {
		_, _ = io.Copy(upstream, conn)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(conn, upstream)
}
