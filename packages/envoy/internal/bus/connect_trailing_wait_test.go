package bus

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	listener := closingDial(t)
	listener.closeNext(1)
	dials := listener.dials
	start := time.Now()
	dialClock := clocktest.New(start)
	returned := runCall(func() (*Client, error) {
		return Connect([]string{listener.url}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithDialClock(dialClock))...)
	})
	testwait.Receive(t, "the constructor's first dial", dials)
	end := start.Add(connectRetryWait)
	standJustBefore(t, dialClock, end, "the wait after the failed first dial, on the dial clock (WithDialClock)")
	requireNothingYet(t, dials, "the constructor's second dial")
	requireNothingYet(t, returned.done, "the constructor's return")
	dialClock.Set(end)
	testwait.Receive(t, "the constructor's second dial, once the dial clock reached the end of the wait after the first", dials)
	client, err := movedUntilReturned(t, dialClock, "the constructor", returned)
	if err != nil {
		t.Fatalf("connect through a listener that closes only the first dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connection().IsConnected() {
		t.Fatal("the constructor returned a client whose connection is not connected")
	}
}

func closingDial(t *testing.T) *closingListener {
	t.Helper()
	server, err := url.Parse(testnats.URL(t))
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

// closingListener is closingDial's listener: url names it, with the user of the row's account.
type closingListener struct {
	url     string
	dials   chan struct{}
	taken   atomic.Int64
	closing atomic.Int64
}

// closeNext has the listener close the next n dials it takes.
func (l *closingListener) closeNext(n int64) {
	l.closing.Add(n)
}

// closingDial takes every dial made of it, however many go unrecorded on dials: a start given a
// deadline tries until it, and a loaded machine that cuts its relayed handshakes at connectTimeout
// has it make more tries than dials holds while its row reads none of them. The row has the
// listener close twice as many dials as dials holds, reads none of them, and requires the Dial of
// the deadline rows (startsWithDeadline), given the test's give-up as its deadline
// (testwait.GiveUpAt), to connect at a dial past those, moving the Dial's waits between tries,
// on a fake, as each is armed (callOnDialClock). A listener that held a dial at its accept once
// dials was full would take no later dial, and the Dial would end at its deadline unconnected.
// Under -timeout 0 there is no give-up to set the deadline at.
func TestClosingDialTakesEveryDialPastWhatDialsHolds(t *testing.T) {
	t.Parallel()
	deadline, bounded := testwait.GiveUpAt(t)
	if !bounded {
		t.Skip("run under a -timeout: under -timeout 0 there is no give-up to set the Dial's deadline at")
	}
	listener := closingDial(t)
	closed := int64(2 * cap(listener.dials))
	listener.closeNext(closed)
	waits := clocktest.New(time.Now())
	_, err := callOnDialClock(t, waits, "the Dial through closingDial", func() (struct{}, error) {
		return struct{}{}, startsWithDeadline[0].start(t, listener.url, waits, deadline)
	})
	if got := listener.taken.Load(); err != nil || got <= closed {
		t.Fatalf("the Dial ended after %d dials with %v: want it connected at a dial past the %d the listener closes", got, err, closed)
	}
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
	done  bool
	armed []time.Time
}

func callOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	return movedUntilReturned(t, dialClock, what, runCall(call))
}

// movedUntilReturned is callOnDialClock for a call already running, which the row may have moved
// past a wait of its own first.
func movedUntilReturned[T any](t *testing.T, dialClock *clocktest.Fake, what string, called *running[T]) (T, error) {
	t.Helper()
	movedUntil(t, dialClock, what+" to return or arm its next wait on the dial clock", called.ended, dialClock.Set)
	return called.await(t, what+" to return")
}

// movedUntil waits until done holds, what naming that wait, and until then hands move the earliest
// wait armed on dialClock each time one is armed, for move to move dialClock there.
func movedUntil(t *testing.T, dialClock *clocktest.Fake, what string, done func() bool, move func(at time.Time)) {
	t.Helper()
	for {
		step := testwait.Until(t, what, func() (dialStep, bool) {
			if done() {
				return dialStep{done: true}, true
			}
			armed := dialClock.Armed()
			return dialStep{armed: armed}, len(armed) > 0
		})
		if step.done {
			return
		}
		move(step.armed[0])
	}
}

func TestAReplacementDialWaitsBetweenItsTriesOnTheDialClock(t *testing.T) {
	t.Parallel()
	listener := closingDial(t)
	dials := listener.dials
	dialClock := clocktest.New(time.Now())
	client, err := callOnDialClock(t, dialClock, "the constructor", func() (*Client, error) {
		return Connect([]string{listener.url}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithClock(clocktest.Held()), WithDialClock(dialClock))...)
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
	testwait.Receive(t, "the replacement's second dial, once the dial clock reached the end of the wait after its first", dials)
	movedUntil(t, dialClock, "the client to hold the connection a replacement dial connected, or the replacement to arm its next wait on the dial clock", func() bool {
		conn := client.Connection()
		return conn != first && conn != nil && conn.IsConnected()
	}, func(at time.Time) {
		requireNothingYet(t, dials, "a replacement dial while its wait on the dial clock is pending")
		dialClock.Set(at)
		testwait.Receive(t, "the replacement's next dial, once the dial clock reached the end of its wait", dials)
	})
}
