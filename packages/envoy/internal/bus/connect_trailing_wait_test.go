package bus

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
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
// and moves only that fake to the wait's end. From there it moves the fake to the end of each
// further wait the constructor arms on it until the constructor returns (moveDialClockUntil): a
// relayed dial can still fail on correct code, when its dial or handshake outlasts connectTimeout
// on the real clock, and the constructor then waits connectRetryWait on the fake again. The row
// then requires the connected client, at least two dials, the first one the listener closed and
// the last one it relayed, and the client's connection on that last one: it never waits out the
// real connectRetryWait. A constructor whose retry waits on WithClock never arms the wait on the
// dial fake, and the row gives up at testwait, naming that wait.
func TestAClientWhoseClockIsHeldStillRetriesAFailedFirstDial(t *testing.T) {
	t.Parallel()
	relayed, dials, closeNext := closingDial(t)
	closeNext()
	start := time.Now()
	dialClock := clocktest.New(start)
	returned := runCall(func() (*Client, error) {
		return Connect([]string{relayed}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithClock(clocktest.Held()), WithDialClock(dialClock))...)
	})
	end := start.Add(connectRetryWait)
	dialClock.AwaitArmedAt(t, "the wait after the failed first dial, on the dial clock (WithDialClock) and not on the client's held clock (WithClock)", end)
	dialClock.Set(end)
	moveDialClockUntil(t, dialClock, "the constructor to retry its failed first dial while the row holds the client's clock (WithClock), and return the client a later dial connected", returned.ended)
	client, err := returned.await(t, "the constructor to return")
	if err != nil {
		t.Fatalf("connect through a listener that closes only the first dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connection().IsConnected() {
		t.Fatal("the constructor returned a client whose connection is not connected")
	}
	requireConnectedOnTheLastDial(t, "the constructor", drained(dials), client.Connection().LocalAddr())
}

// The retry after a failed first dial waits on the dial clock (WithDialClock) and on no other: a
// client given a fake as its dial clock alone, with no WithClock, arms the wait after its failed
// first dial on that fake at exactly connectRetryWait past the fake's start, and while the fake
// stands just before that wait's end the wait is still pending, no second dial has been recorded
// and the constructor has not returned; once the fake reaches the end, the constructor dials
// again, and the row moves the fake to the end of each further wait the constructor arms on it
// until it returns the client (moveDialClockUntil): a relayed dial can still fail on correct code,
// when its dial or handshake outlasts connectTimeout on the real clock. The row then requires at
// least two dials, the first one the listener closed and the last one it relayed, and the client's
// connection on that last one. The listener is the row's own, which the row has close the next
// dial it takes, the first, before it starts the constructor (closingDial), and each wait for a
// fact is testwait's or the fake's (AwaitArmedAt). A constructor that put the retry on the wall
// clock, or on the client's own clock (WithClock), which is the wall clock here since the row sets
// none, never arms the wait on the fake, and the row gives up at testwait naming that wait.
func TestTheRetryAfterAFailedFirstDialWaitsOnTheDialClock(t *testing.T) {
	t.Parallel()
	relayed, dials, closeNext := closingDial(t)
	closeNext()
	start := time.Now()
	dialClock := clocktest.New(start)
	returned := runCall(func() (*Client, error) {
		return Connect([]string{relayed}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithDialClock(dialClock))...)
	})
	firstDial := testwait.Receive(t, "the constructor's first dial", dials)
	end := start.Add(connectRetryWait)
	standJustBefore(t, dialClock, end, "the wait after the failed first dial, on the dial clock (WithDialClock)")
	requireNothingYet(t, dials, "the constructor's second dial")
	requireNothingYet(t, returned.done, "the constructor's return")
	dialClock.Set(end)
	moveDialClockUntil(t, dialClock, "the constructor to return the client a later dial connected, once the dial clock reached the end of the wait after the first", returned.ended)
	client, err := returned.await(t, "the constructor to return")
	if err != nil {
		t.Fatalf("connect through a listener that closes only the first dial: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	if !client.Connection().IsConnected() {
		t.Fatal("the constructor returned a client whose connection is not connected")
	}
	requireConnectedOnTheLastDial(t, "the constructor", append([]*listenedDial{firstDial}, drained(dials)...), client.Connection().LocalAddr())
}

// closingDial is the URL of a listener of the row's own, with dials, on which it records each dial
// it takes, in the order it takes them, as a listenedDial, and closeNext, which has the listener
// close the next dial it takes: it closes that one and relays every other to an account of the
// row's own on the shared server (relayTo), which records on the dial how its relay ended. The row
// picks the dial by when it calls closeNext: a call before the constructor starts closes the
// constructor's first dial, and a call once the constructor has returned closes the first dial
// made after that, a replacement's. Each dial is recorded before the listener closes or relays it,
// so before the connect sees that dial fail, and dials holds one dial more than a connect may make,
// so an extra one is recorded rather than held at the accept. When the row fails, at a give-up or
// at any other failure, a cleanup logs every dial the listener took and what it did with each, as
// they stand then, so the failure names a later dial that failed too and how its relay ended.
func closingDial(t *testing.T) (string, chan *listenedDial, func()) {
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
	dials := make(chan *listenedDial, connectTries+1)
	var (
		takenMu sync.Mutex
		taken   []*listenedDial
	)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		takenMu.Lock()
		defer takenMu.Unlock()
		t.Logf("the dials the row's listener took: %s", describeDials(taken))
	})
	var closing atomic.Bool
	go func() {
		for n := 1; ; n++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dial := &listenedDial{n: n, from: conn.RemoteAddr().String(), closed: closing.CompareAndSwap(true, false)}
			takenMu.Lock()
			taken = append(taken, dial)
			takenMu.Unlock()
			dials <- dial
			if dial.closed {
				_ = conn.Close()
				continue
			}
			go relayTo(conn, server.Host, dial)
		}
	}()
	relayed := *server
	relayed.Host = listener.Addr().String()
	return relayed.String(), dials, func() { closing.Store(true) }
}

// listenedDial is one dial closingDial's listener took: n, its place in the order the listener
// took dials, from 1; from, the dialler's address, which is the local address of the client's
// connection on it; closed, whether the listener closed it at once; and for a dial it relayed,
// ended, how the relay ended (relayTo), empty while the relay still carries it.
type listenedDial struct {
	n      int
	from   string
	closed bool
	mu     sync.Mutex
	ended  string
}

// relayEnded records how the dial's relay ended, the first end it is told of: a relay that ends at
// one side's end then closes the other, whose end says nothing more.
func (d *listenedDial) relayEnded(how string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended == "" {
		d.ended = how
	}
}

// String names the dial and what the listener did with it, as a failure prints it.
func (d *listenedDial) String() string {
	if d.closed {
		return fmt.Sprintf("dial %d from %s: closed by the listener", d.n, d.from)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended == "" {
		return fmt.Sprintf("dial %d from %s: relayed, and the relay still carries it", d.n, d.from)
	}
	return fmt.Sprintf("dial %d from %s: relayed, and the relay ended: %s", d.n, d.from, d.ended)
}

// describeDials names each of dials and what the listener did with it, in order.
func describeDials(dials []*listenedDial) string {
	if len(dials) == 0 {
		return "none"
	}
	described := make([]string, len(dials))
	for i, dial := range dials {
		described[i] = dial.String()
	}
	return strings.Join(described, "; ")
}

// drained is every dial dials holds now, in order, read without waiting for another.
func drained(dials chan *listenedDial) []*listenedDial {
	var got []*listenedDial
	for {
		select {
		case dial := <-dials:
			got = append(got, dial)
		default:
			return got
		}
	}
}

// requireConnectedOnTheLastDial fails t unless dials, the dials who (the constructor or the
// replacement) made through closingDial's listener, in the order the listener took them, are at
// least two, the first one the listener closed and the last one it relayed. It waits for every
// dial between them to be closed by the listener or have its relay end, then requires localAddr,
// the local address of the client's connection, to be that last dial's. A relayed try can fail at
// nats.go's real-clock connect timeout, so extra tries are allowed, but no abandoned try may stay
// open beside the connection it returned. Each failure names the dials it found.
func requireConnectedOnTheLastDial(t *testing.T, who string, dials []*listenedDial, localAddr string) {
	t.Helper()
	if len(dials) < 2 || !dials[0].closed || dials[len(dials)-1].closed {
		t.Fatalf("%s's dials: %s; want at least two, the first one closed by the listener and the last one relayed", who, describeDials(dials))
	}
	testwait.Until(t, who+"'s abandoned intermediate dials to close (last read: open dials)", func() (string, bool) {
		var open []*listenedDial
		for _, dial := range dials[1 : len(dials)-1] {
			if dial.closed {
				continue
			}
			dial.mu.Lock()
			ended := dial.ended != ""
			dial.mu.Unlock()
			if !ended {
				open = append(open, dial)
			}
		}
		return describeDials(open), len(open) == 0
	})
	if last := dials[len(dials)-1]; localAddr != last.from {
		t.Fatalf("the client's connection is from %q, want from %s's last dial, from %s; %s's dials: %s", localAddr, who, last.from, who, describeDials(dials))
	}
}

// relayTo carries conn to the server at host and back until either side closes, then closes both,
// and records on dial how the relay ended (listenedDial.relayEnded): the error of its dial of the
// server when it could not reach it, else the first of its two copies to end, at its side's close
// or at an error.
func relayTo(conn net.Conn, host string, dial *listenedDial) {
	defer conn.Close()
	upstream, err := net.Dial("tcp", host)
	if err != nil {
		dial.relayEnded(fmt.Sprintf("its dial of the server failed: %v", err))
		return
	}
	defer upstream.Close()
	copyEnded := func(from string, err error) {
		if err == nil {
			dial.relayEnded(from + " closed its side")
			return
		}
		dial.relayEnded(fmt.Sprintf("the copy from %s failed: %v", from, err))
	}
	go func() {
		_, err := io.Copy(upstream, conn)
		copyEnded("the dialler", err)
		_ = upstream.Close()
	}()
	_, err = io.Copy(conn, upstream)
	copyEnded("the server", err)
}

// dialStep is one reading of moveDialClockUntil: whether what it waits for has come, or the waits
// pending on its dial clock until then.
type dialStep struct {
	done  bool
	armed []time.Time
}

// callOnDialClock makes call, whose connect waits between its tries on dialClock (WithDialClock),
// on a goroutine of its own (runCall), moves dialClock to each wait call arms on it until call has
// returned (moveDialClockUntil), and returns what call returned. So call makes every dial and
// waits out every wait it would make on the wall clock, the row waits out none of them, and a
// constructor whose first dial a loaded machine fails tries again rather than wait on a clock
// nothing moves.
func callOnDialClock[T any](t *testing.T, dialClock *clocktest.Fake, what string, call func() (T, error)) (T, error) {
	t.Helper()
	called := runCall(call)
	moveDialClockUntil(t, dialClock, what+" to return", called.ended)
	return called.await(t, what+" to return")
}

// moveDialClockUntil moves dialClock (WithDialClock) to each wait a connect arms on it, once the
// connect has armed it, until done reports true: the wait after each failed dial, the last one
// included. A row passes as done the end of a call it already started (running.ended, as
// callOnDialClock does), or what a recovery's replacement dial ends in, the client's hold of a
// connected replacement. Each wait is testwait's, so a connect that neither makes done true nor
// arms a wait fails the row at the give-up, naming what, rather than hang the test binary to its
// -timeout. dialClock must be a clock that only the connect's waits between its tries run on: a
// client's own clock (WithClock) carries a start's read limits and its hang guard too, which a
// move would fire early.
func moveDialClockUntil(t *testing.T, dialClock *clocktest.Fake, what string, done func() bool) {
	t.Helper()
	for {
		step := testwait.Until(t, what+", or the connect to arm its next wait on the dial clock", func() (dialStep, bool) {
			if done() {
				return dialStep{done: true}, true
			}
			armed := dialClock.Armed()
			return dialStep{armed: armed}, len(armed) > 0
		})
		if step.done {
			return
		}
		dialClock.Set(step.armed[0])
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
// recorded; once the fake reaches it, the replacement dials again, and the row moves the fake to
// the end of each further wait the replacement arms on it until the client holds a connected
// replacement (moveDialClockUntil): a relayed dial can still fail on correct code, when its dial
// or handshake outlasts connectTimeout on the real clock. The row then requires at least two dials
// of the replacement's, the first one the listener closed and the last one it relayed, and the
// client's connection on that last one. Each wait for a fact is testwait's or the fake's
// (AwaitArmedAt). A replacement dial that waited on the held WithClock never arms the wait on the
// dial fake, and the row gives up at testwait naming that wait.
func TestAReplacementDialWaitsBetweenItsTriesOnTheDialClock(t *testing.T) {
	t.Parallel()
	relayed, dials, closeNext := closingDial(t)
	dialClock := clocktest.New(time.Now())
	client, err := callOnDialClock(t, dialClock, "the constructor", func() (*Client, error) {
		return Connect([]string{relayed}, answered(t, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithClock(clocktest.Held()), WithDialClock(dialClock))...)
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
	closeNext()
	first := client.Connection()
	first.Close()
	firstDial := testwait.Receive(t, "the replacement's first dial, which the listener closes", dials)
	end := start.Add(connectRetryWait)
	standJustBefore(t, dialClock, end, "the wait after the replacement's failed first dial, on the dial clock (WithDialClock) and not on the client's held clock (WithClock)")
	requireNothingYet(t, dials, "the replacement's second dial")
	dialClock.Set(end)
	moveDialClockUntil(t, dialClock, "the client to hold the connection a later dial of its replacement connected", func() bool {
		conn := client.Connection()
		return conn != first && conn != nil && conn.IsConnected()
	})
	requireConnectedOnTheLastDial(t, "the replacement", append([]*listenedDial{firstDial}, drained(dials)...), client.Connection().LocalAddr())
}
