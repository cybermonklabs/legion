package bus

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// dialCounter is the URL of a listener of the row's own and the count of the dials it has taken.
// Each dial is counted as it is accepted, so before the start sees it fail. With hold, it keeps
// each connection open and sends nothing, as a server that never answers the handshake does, until
// the row ends; without, it closes each at once, so each try fails as soon as it is made.
func dialCounter(t *testing.T, hold bool) (string, *atomic.Int64) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		dials atomic.Int64
		mu    sync.Mutex
		held  []net.Conn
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
			dials.Add(1)
			if !hold {
				_ = conn.Close()
				continue
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	return "nats://" + listener.Addr().(*net.TCPAddr).String(), &dials
}

// A start given a deadline keeps trying past connectTries until that deadline, and ends there,
// with the deadline's error: a test's start whose server answers late is answered by the test's
// give-up rather than failed by a count of tries the give-up is still far from. The server here
// closes each dial at once. The row moves the start's waits between tries, on a fake, for one try
// more than connectTries, then holds them, so the start is left waiting on that fake until its
// deadline on the wall clock. A start that stopped after connectTries tries ends before its
// deadline after exactly that many, and the row fails naming the count.
func TestAStartWithADeadlineTriesPastTenUntilItsDeadline(t *testing.T) {
	t.Parallel()
	for _, row := range startsWithDeadline {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, dials := dialCounter(t, false)
			waits := clocktest.New(time.Now())
			deadline := time.Now().Add(5 * time.Second)
			started := runCall(func() (struct{}, error) { return struct{}{}, row.start(t, url, waits, deadline) })
			for moved := 0; moved <= connectTries; moved++ {
				step := testwait.Until(t, fmt.Sprintf("the start to end or arm its wait after try %d", moved+1), func() (dialStep, bool) {
					if started.ended() {
						return dialStep{returned: true}, true
					}
					armed := waits.Armed()
					return dialStep{armed: armed}, len(armed) > 0
				})
				if step.returned {
					break
				}
				waits.Set(step.armed[0])
			}
			_, err := started.await(t, "the start to end at its deadline")
			ended := time.Now()
			if got := dials.Load(); got <= connectTries {
				t.Fatalf("the %s start ended after %d tries, %s before its deadline: want it to try past connectTries (%d) until its deadline", row.name, got, deadline.Sub(ended), connectTries)
			}
			if ended.Before(deadline) {
				t.Fatalf("the %s start ended %s before its deadline", row.name, deadline.Sub(ended))
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the %s start ended with %v, want its deadline's %v", row.name, err, context.DeadlineExceeded)
			}
		})
	}
}

// A start given a deadline ends at that deadline even while a try is still in its handshake: the
// server here takes each dial and never answers, so each try would wait out connectTimeout, and
// the start's waits between tries stand on a fake nothing moves. The first try's handshake is cut
// to what remains of the deadline, and the start ends at it after that one try, with the
// deadline's error. A start that left the deadline unread waits out connectTimeout and then the
// wait after that try on the fake, and the row fails at its give-up naming the start's end.
func TestAStartWithADeadlineEndsAtItWhileAServerHoldsTheHandshake(t *testing.T) {
	t.Parallel()
	for _, row := range startsWithDeadline {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, dials := dialCounter(t, true)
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
			if got := dials.Load(); got != 1 {
				t.Fatalf("the %s start made %d tries, want the one its deadline cut", row.name, got)
			}
		})
	}
}
