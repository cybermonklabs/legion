package bus

import (
	"context"
	"errors"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startWithDeadline is one way a start in the foreground dials, given a deadline
// (WithStartDeadline): waits is the fake its waits between tries run on, the dial clock
// (WithDialClock), or, for a start that waits out refusals of its credential, the start clock
// (WithStartClock).
type startWithDeadline struct {
	name  string
	start func(t *testing.T, url string, waits *clocktest.Fake, deadline time.Time) error
}

var startsWithDeadline = []startWithDeadline{
	{"Dial", func(t *testing.T, url string, waits *clocktest.Fake, deadline time.Time) error {
		conn, err := Dial(t.Name(), []string{url}, lookupOf(nil), WithDialClock(waits), WithStartDeadline(deadline))
		if err == nil {
			conn.Close()
		}
		return err
	}},
	{"Connect", func(t *testing.T, url string, waits *clocktest.Fake, deadline time.Time) error {
		client, err := Connect([]string{url}, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithDialClock(waits), WithStartDeadline(deadline))
		if err == nil {
			client.Close()
		}
		return err
	}},
	{"Connect with a credential wait", func(t *testing.T, url string, waits *clocktest.Fake, deadline time.Time) error {
		client, err := Connect([]string{url}, WithName(t.Name()), WithEnvironment(lookupOf(nil)), WithStartClock(waits),
			WithCredentialWait(time.Hour, nil, nil), WithStartDeadline(deadline))
		if err == nil {
			client.Close()
		}
		return err
	}},
}

// failingDials is the URL of a listener of the row's own that takes each dial and fails it. With
// hold, it keeps each connection open and sends nothing, as a server that never answers the
// handshake does, until the row ends; without, it closes each at once, so each try fails as soon
// as it is made.
func failingDials(t *testing.T, hold bool) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		mu   sync.Mutex
		held []net.Conn
	)
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if !hold {
				_ = conn.Close()
				continue
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	return "nats://" + listener.Addr().(*net.TCPAddr).String()
}

// closingFirst is the URL of a listener of the row's own and the count of the dials it has taken:
// it closes the first n dials at once, so each of those tries fails as soon as it is made, and
// relays every later one to an account of the row's own on the shared server (relayTo). Each dial
// is counted as it is accepted, so before the start sees it fail or connect.
func closingFirst(t *testing.T, n int64) (string, *atomic.Int64) {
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
	var dials atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if dials.Add(1) <= n {
				_ = conn.Close()
				continue
			}
			go relayTo(conn, server.Host)
		}
	}()
	relayed := *server
	relayed.Host = listener.Addr().String()
	return relayed.String(), &dials
}

// A start given a deadline keeps trying past connectTries while its deadline is ahead: a test's
// start whose server answers late is answered by the test's give-up rather than failed by a count
// of tries the give-up is still far from. The deadline here is the test's give-up
// (testwait.GiveUpAt). The listener closes the first connectTries+1 dials at once and relays every
// later one to the shared server (closingFirst), and the row moves the start's waits between
// tries, on a fake, as each is armed, until the start returns (callOnDialClock): the start that
// keeps trying connects at its first dial past those, a fact the row waits for up to the give-up.
// A try whose handshake a loaded machine cuts at connectTimeout is one more try, and the row asks
// only for more than connectTries, so no machine's speed decides the count. A start that stopped
// after connectTries tries returns the last dial's error after exactly that many, and the row
// fails naming the count. Under -timeout 0 there is no give-up to set the deadline at.
func TestAStartWithADeadlineTriesPastTenUntilItConnects(t *testing.T) {
	t.Parallel()
	for _, row := range startsWithDeadline {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deadline, bounded := testwait.GiveUpAt(t)
			if !bounded {
				t.Skip("run under a -timeout: under -timeout 0 there is no give-up to set the start's deadline at")
			}
			url, dials := closingFirst(t, connectTries+1)
			waits := clocktest.New(time.Now())
			_, err := callOnDialClock(t, waits, "the "+row.name+" start", func() (struct{}, error) {
				return struct{}{}, row.start(t, url, waits, deadline)
			})
			if got := dials.Load(); err != nil || got <= connectTries {
				t.Fatalf("the %s start ended after %d tries with %v: want it to try past connectTries (%d) until it connected", row.name, got, err, connectTries)
			}
		})
	}
}

// A start given a deadline ends at that deadline, with the deadline's error, wherever it stands
// then: in a try's handshake, where the listener takes each dial and never answers, or in its wait
// after a try, where the listener closes each dial at once (failingDials). The start's waits
// between tries stand on a fake nothing moves, so a start that left its deadline unread waits on
// that fake for good, and the row fails at its give-up naming the start's end. The deadline, two
// seconds on the wall clock, is the row's subject, and the row asserts only what holds however late
// the machine runs the start: it ends with the deadline's error, and not before the deadline. It
// counts no tries, since a loaded machine can reach the deadline before the first.
func TestAStartWithADeadlineEndsAtIt(t *testing.T) {
	t.Parallel()
	for _, stands := range []struct {
		name string
		hold bool
	}{
		{"in a handshake the server holds", true},
		{"in its wait after a try", false},
	} {
		for _, row := range startsWithDeadline {
			t.Run(stands.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				url := failingDials(t, stands.hold)
				deadline := time.Now().Add(2 * time.Second)
				started := runCall(func() (struct{}, error) { return struct{}{}, row.start(t, url, clocktest.New(time.Now()), deadline) })
				_, err := started.await(t, "the start to end at its deadline")
				ended := time.Now()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the %s start ended with %v, want its deadline's %v", row.name, err, context.DeadlineExceeded)
				}
				if ended.Before(deadline) {
					t.Fatalf("the %s start ended %s before its deadline", row.name, deadline.Sub(ended))
				}
			})
		}
	}
}
