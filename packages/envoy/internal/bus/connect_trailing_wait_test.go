package bus

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAConnectThatFailsEveryTryWaitsAfterItsLastAsBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		connect func(t *testing.T, url string, fake *clocktest.Fake) error
	}{
		{"Dial", func(t *testing.T, url string, fake *clocktest.Fake) error {
			conn, err := Dial(t.Name(), []string{url}, lookupOf(nil), WithDialClock(fake))
			if err == nil {
				conn.Close()
			}
			return err
		}},
		{"Connect", func(t *testing.T, url string, fake *clocktest.Fake) error {
			client, err := Connect([]string{url}, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithDialClock(fake))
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
			select {
			case <-dials:
				t.Fatalf("the connect dialled more than %d times", connectTries)
			default:
			}
		})
	}
}

func TestTheRetryAfterAFailedFirstDialWaitsOnTheDialClock(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	listener := closingDialTo(t, uri)
	listener.closeNext(1)
	dials := listener.dials
	start := time.Now()
	dialClock := clocktest.New(start)
	returned := runCall(func() (*Client, error) {
		return Connect([]string{listener.url}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), handshakesUntilTheGiveUp(t), WithDialClock(dialClock))...)
	})
	testwait.Receive(t, "the constructor's first dial", dials)
	end := start.Add(connectRetryWait)
	standJustBefore(t, dialClock, end, "the wait after the failed first dial, on the dial clock (WithDialClock)")
	requireNothingYet(t, dials, "the constructor's second dial")
	requireNothingYet(t, returned.done, "the constructor's return")
	dialClock.Set(end)
	client, err := returned.await(t, "the constructor to return the client its second dial connected, once the dial clock reached the end of the wait after the first")
	if err != nil {
		t.Fatalf("connect through a listener that closes only the first dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connection().IsConnected() {
		t.Fatal("the constructor returned a client whose connection is not connected")
	}
	if got := 1 + len(dials); got != 2 {
		t.Fatalf("the constructor dialled %d times, want 2: one closed, one connected", got)
	}
}

// handshakesUntilTheGiveUp gives each try of the client a connect timeout at the test's give-up in
// place of connectTimeout: the bound of its TCP dial, its SOCKS5 negotiation and its NATS handshake
// (connectTrying), which a loaded machine can pass, making one dial more than the row counts.
// WithCredential is the client's one option that takes a nats.Option; the rows that take it reach
// servers that ask for no credential.
func handshakesUntilTheGiveUp(t *testing.T) DialOption {
	return WithCredential(nats.Timeout(untilGiveUp(t)), nil)
}

func closingDial(t *testing.T) *closingListener {
	t.Helper()
	return closingDialTo(t, testnats.URL(t))
}

// closingDialTo relays to the server at uri. A row that counts dials relays to a server of its own
// that asks for no credential: the shared server cuts a handshake whose CONNECT comes 2 s after its
// INFO (nats-server's auth timeout), one dial more on a loaded machine.
func closingDialTo(t *testing.T, uri string) *closingListener {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the test server's URL: %v", err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	relayed := *server
	relayed.Host = listener.Addr().String()
	l := &closingListener{url: relayed.String(), dials: make(chan struct{}, connectTries+1)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			l.taken.Add(1)
			select {
			case l.dials <- struct{}{}:
			default:
			}
			// Only this loop takes from closing, so a count it reads above zero is still above zero
			// when it takes one.
			if l.closing.Load() > 0 {
				l.closing.Add(-1)
				_ = conn.Close()
				continue
			}
			go relayTo(conn, server.Host)
		}
	}()
	return l
}

type closingListener struct {
	url     string
	dials   chan struct{}
	taken   atomic.Int64
	closing atomic.Int64
}

func (l *closingListener) closeNext(n int64) {
	l.closing.Add(n)
}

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

type dialStep struct {
	returned bool
	armed    []time.Time
}

func callOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	called := runCall(call)
	for {
		step := testwait.Until(t, what+" to return or arm its next wait on the dial clock", func() (dialStep, bool) {
			if called.ended() {
				return dialStep{returned: true}, true
			}
			armed := dialClock.Armed()
			return dialStep{armed: armed}, len(armed) > 0
		})
		if step.returned {
			return called.await(t, what+" to return")
		}
		dialClock.Set(step.armed[0])
	}
}

func TestAReplacementDialWaitsBetweenItsTriesOnTheDialClock(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	listener := closingDialTo(t, uri)
	dials := listener.dials
	dialClock := clocktest.New(time.Now())
	client, err := callOnDialClock(t, dialClock, "the constructor", func() (*Client, error) {
		return Connect([]string{listener.url}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), handshakesUntilTheGiveUp(t), WithClock(clocktest.Held()), WithDialClock(dialClock))...)
	})
	if err != nil {
		t.Fatalf("connect through a listener that relays every dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	for len(dials) > 0 {
		<-dials
	}
	start := dialClock.Now()
	listener.closeNext(1)
	first := client.Connection()
	first.Close()
	testwait.Receive(t, "the replacement's first dial, which the listener closes", dials)
	end := start.Add(connectRetryWait)
	standJustBefore(t, dialClock, end, "the wait after the replacement's failed first dial, on the dial clock (WithDialClock) and not on the client's held clock (WithClock)")
	requireNothingYet(t, dials, "the replacement's second dial")
	dialClock.Set(end)
	testwait.Until(t, "the client to hold the connection its replacement's second dial connected", func() (struct{}, bool) {
		conn := client.Connection()
		return struct{}{}, conn != first && conn != nil && conn.IsConnected()
	})
	if got := 1 + len(dials); got != 2 {
		t.Fatalf("the replacement dialled %d times, want 2: one closed, one relayed", got)
	}
}
