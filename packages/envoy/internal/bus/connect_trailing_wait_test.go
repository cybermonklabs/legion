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

// A connect that no server answers dials connectTries times and waits connectRetryWait after each
// dial that fails, the last one included, before it returns the last dial's error: every caller of
// Connect, ConnectOwningStream without a credential wait, Dial and a client's recovery keeps that
// start as it was before the listener's credential wait came in. The server here accepts each dial,
// records it and closes it at once, so each dial fails as soon as it is made.
//
// The connect is Dial's, and the constructor's start (Connect, startClient), each given a fake as
// its dial clock (WithDialClock) and an environment that names nothing, so it dials directly with
// no credential. After each failed dial, the last one included, the connect arms a wait of exactly
// connectRetryWait on that fake, and while the fake stands just before that wait's end the wait is
// still pending, no further dial has been recorded and the call has not returned; the next dial,
// or after the last one the call's error, comes only once the fake reaches it. A connect that
// dropped the wait after its last dial returns while the fake stands before that wait, and one that
// waited on the wall clock, or on the client's own clock (WithClock), which the row leaves at the
// wall clock, never arms the wait on the fake, and the row fails.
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
// failed first dial, and its constructor returns the client a later dial connected: the held
// WithClock holds no dial retry, since the wait between connect tries runs on the dial clock
// (WithDialClock). A row holds WithClock on a fake to hold a timer of its own, such as the life
// check's period, and a first dial that a loaded machine fails would otherwise leave its
// constructor waiting connectRetryWait on that fake for good. The row holds WithClock
// (clocktest.Held) and gives the client a fake of its own as its dial clock; before it starts the
// constructor it has its listener close the next dial it takes, the first, and the listener relays
// every later one to an account of the row's own on the shared server (closingDial). It starts the
// constructor on a goroutine, waits for the wait after the failed dial to be armed on the dial fake
// at exactly connectRetryWait past the fake's start (AwaitArmedAt, which waits through testwait),
// moves only that fake to the wait's end, and then moves it past each later wait the constructor
// arms on it until the constructor returns the connected client (movedUntilReturned): it never
// waits out the real connectRetryWait, and a relayed handshake a loaded machine cuts at
// connectTimeout is one more try, not the row's failure. A constructor whose retry waits on
// WithClock never arms the wait on the dial fake, and the row gives up at testwait, naming that
// wait.
func TestAClientWhoseClockIsHeldStillRetriesAFailedFirstDial(t *testing.T) {
	t.Parallel()
	listener := closingDial(t)
	listener.closeNext(1)
	start := time.Now()
	dialClock := clocktest.New(start)
	returned := runCall(func() (*Client, error) {
		return Connect([]string{listener.url}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithClock(clocktest.Held()), WithDialClock(dialClock))...)
	})
	end := start.Add(connectRetryWait)
	dialClock.AwaitArmedAt(t, "the wait after the failed first dial, on the dial clock (WithDialClock) and not on the client's held clock (WithClock)", end)
	dialClock.Set(end)
	client, err := movedUntilReturned(t, dialClock, "the constructor, retrying its failed first dial while the row holds the client's clock (WithClock),", returned)
	if err != nil {
		t.Fatalf("connect through a listener that closes only the first dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connection().IsConnected() {
		t.Fatal("the constructor returned a client whose connection is not connected")
	}
}

// The retry after a failed first dial waits on the dial clock (WithDialClock) and on no other: a
// client given a fake as its dial clock alone, with no WithClock, arms the wait after its failed
// first dial on that fake at exactly connectRetryWait past the fake's start, and while the fake
// stands just before that wait's end the wait is still pending, no second dial has been recorded
// and the constructor has not returned; once the fake reaches the end, the second dial comes, and
// the constructor returns the client a dial connected, the row moving the fake past each later
// wait it arms (movedUntilReturned), so a relayed handshake a loaded machine cuts at
// connectTimeout is one more try, not the row's failure. The listener is the row's own, which the
// row has close the next dial it takes, the first, before it starts the constructor
// (closingDial), and each wait for a fact is testwait's or the fake's (AwaitArmedAt). A
// constructor that put the retry on the wall clock, or on the client's own clock (WithClock), which
// is the wall clock here since the row sets none, never arms the wait on the fake, and the row
// gives up at testwait naming that wait.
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

// closingDial is a listener of the row's own that relays each dial it takes to an account of the
// row's own on the shared server (relayTo), except each dial the row has it close (closeNext),
// which it closes at once, so that try fails as soon as it is made. The row picks those dials by
// when it calls closeNext: a call before a start begins closes the start's first dials, and a call
// once the constructor has returned closes the first dials made after that, a replacement's. The
// listener counts each dial it takes (taken) and records it on dials, both before it closes or
// relays that dial, so before the connect sees it fail or connect. dials holds one dial more than a
// connect without a deadline makes, so such a connect's extra dial is recorded and a row can read
// that it came. A dial taken while dials is full is closed or relayed all the same, unrecorded: a
// start given a deadline tries until it, as many times as a loaded machine's cuts of its
// handshakes at connectTimeout make it, and a row that reads none of those dials must not stop the
// listener taking the next.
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
// listener close twice as many dials as dials holds, reads none of them, and requires a Dial given
// the test's give-up as its deadline (testwait.GiveUpAt) to connect at a dial past those, moving
// the Dial's waits between tries, on a fake, as each is armed (callOnDialClock). A listener that
// held a dial at its accept once dials was full would take no later dial, and the Dial would end
// at its deadline unconnected. Under -timeout 0 there is no give-up to set the deadline at.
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
		conn, err := Dial(t.Name(), []string{listener.url}, lookupOf(nil), WithDialClock(waits), WithStartDeadline(deadline))
		if err == nil {
			conn.Close()
		}
		return struct{}{}, err
	})
	if got := listener.taken.Load(); err != nil || got <= closed {
		t.Fatalf("the Dial ended after %d dials with %v: want it connected at a dial past the %d the listener closes", got, err, closed)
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

// dialStep is one reading of movedUntil, the loop movedUntilReturned and callOnDialClock wait
// through: whether what it waits for has come, or the waits pending on its dial clock while it has
// not.
type dialStep struct {
	done  bool
	armed []time.Time
}

// callOnDialClock makes call, whose connect waits between its tries on dialClock (WithDialClock),
// on a goroutine of its own (runCall), and returns what call returned once it has returned. Until
// then it moves dialClock to each wait call arms on it, once call has armed it: the wait after each
// failed dial, the last one included. So call makes every dial and waits out every wait it would
// make on the wall clock, the row waits out none of them, and a constructor whose first dial a
// loaded machine fails tries again rather than wait on a clock nothing moves. Each wait is
// testwait's, so a call that neither returns nor arms a wait fails the row at the give-up, naming
// what, rather than hang the test binary to its -timeout. dialClock must be a clock that only the
// connect's waits between its tries run on: a client's own clock (WithClock) carries a start's read
// limits and its hang guard too, which a move would fire early.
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
// movedUntilReturned's move is dialClock.Set alone; a row that reads its dials around each move
// passes a move that does.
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

// A recovery's replacement dial (ensureConnWithContext) waits between its tries on the dial clock
// (WithDialClock), as the constructor's start and Dial do, and not on the client's own clock
// (WithClock), which the row holds. The row builds the client through callOnDialClock, which moves
// the dial fake past each wait the constructor arms, and its listener relays the constructor's
// dials (closingDial). Once the constructor has returned, the row has the listener close the next
// dial it takes, the replacement's first, and closes the client's connection: the replacement's
// failed first try arms the wait after it on the dial fake at exactly connectRetryWait past the
// fake's moment then; while the fake stands just before that end, no further dial has been
// recorded; once the fake reaches it, the next dial comes. Each later dial comes the same way:
// a relayed handshake a loaded machine cuts at connectTimeout arms another wait on the dial fake,
// no dial comes while it is pending, and the next comes once the row moves the fake past it, until
// the client holds the connected replacement. The row counts no dials. Each wait for a fact is
// testwait's or the fake's (AwaitArmedAt). A replacement dial that waited on the held WithClock, or
// on the wall clock, never arms the wait on the dial fake, and the row gives up at testwait naming
// that wait.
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
	// Each dial of the constructor's was recorded before it returned, so what is left is the
	// replacement's from here.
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
