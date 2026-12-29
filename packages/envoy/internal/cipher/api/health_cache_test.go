package api

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheEdgesHealthPingsPostgresAtMostOnceASecond(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0)
	now := start
	pings := 0
	failing := errors.New("database away")
	answer := error(nil)
	c := &cachedPing{
		ping: func(ctx context.Context) error { pings++; return answer },
		now:  func() time.Time { return now },
	}
	for i := range 100 {
		now = start.Add(time.Duration(i) * 9 * time.Millisecond)
		if err := c.result(context.Background()); err != nil {
			t.Fatalf("check %d = %v, want nil", i, err)
		}
	}
	if pings != 1 {
		t.Fatalf("100 checks within %s pinged %d times, want 1", healthCacheFor, pings)
	}

	answer = failing
	now = start.Add(healthCacheFor)
	for i := range 50 {
		if err := c.result(context.Background()); !errors.Is(err, failing) {
			t.Fatalf("check %d after the cache ran out = %v, want the new ping's failure", i, err)
		}
	}
	if pings != 2 {
		t.Fatalf("a check after %s and 49 more within it pinged %d times in all, want 2", healthCacheFor, pings)
	}
}

type healthWaiterContext struct {
	context.Context
	waiting chan struct{}
}

func (c healthWaiterContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestTheEdgesHealthWaitersLeaveWhenTheirRequestEnds(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	fake := clocktest.New(now)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var pings int
	c := &cachedPing{
		ping: func(context.Context) error {
			pings++
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			return nil
		},
		now: func() time.Time { return now },
	}
	first := make(chan error, 1)
	releasePing := sync.OnceFunc(func() { close(release) })
	defer releasePing()
	go func() { first <- c.result(t.Context()) }()
	testwait.Receive(t, "the first health check's ping to start", started)

	const wait = 50 * time.Millisecond
	waiting, cancel := fake.WithTimeout(t.Context(), wait)
	defer cancel()
	waiter := healthWaiterContext{Context: waiting, waiting: make(chan struct{}, 1)}
	left := make(chan error, 1)
	go func() { left <- c.result(waiter) }()
	testwait.Receive(t, "the second health check to wait on the first ping", waiter.waiting)
	fake.Advance(wait)
	if err := testwait.Receive(t, "the second health check to leave", left); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the waiting check whose request ended = %v, want its own deadline", err)
	}
	releasePing()
	if err := testwait.Receive(t, "the first health check to finish", first); err != nil {
		t.Fatalf("the first check = %v, want its ping's nil", err)
	}
	if err := c.result(t.Context()); err != nil || pings != 1 {
		t.Fatalf("a check after the ping ended = %v with %d pings in all, want nil from the one ping", err, pings)
	}
}

func TestTheEdgesHealthPingOutlivesACallerWhoLeaves(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	release := make(chan struct{})
	releasePing := sync.OnceFunc(func() { close(release) })
	defer releasePing()
	started := make(chan context.Context, 1)
	var pings int
	c := &cachedPing{
		ping: func(ctx context.Context) error {
			pings++
			started <- ctx
			select {
			case <-release:
			case <-ctx.Done():
			}
			return ctx.Err()
		},
		now:    func() time.Time { return now },
		timers: clocktest.New(now),
	}
	leaving, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- c.result(leaving) }()
	pingCtx := testwait.Receive(t, "the departing caller's health ping to start", started)
	cancel()
	if err := pingCtx.Err(); err != nil {
		t.Fatalf("the ping's context once its caller's request ended = %v, want it running still", err)
	}
	releasePing()
	if err := testwait.Receive(t, "the departing caller's health ping to finish", first); err != nil {
		t.Fatalf("the check whose request ended = %v, want its ping's nil", err)
	}
	if err := c.result(t.Context()); err != nil || pings != 1 {
		t.Fatalf("the check after one whose caller left = %v with %d pings in all, want nil from the one ping", err, pings)
	}
}

func TestTheEdgesHealthPingsAgainAfterAPingThatPanicked(t *testing.T) {
	t.Parallel()
	var pings int
	c := &cachedPing{
		ping: func(context.Context) error {
			pings++
			if pings == 1 {
				panic("the driver panicked")
			}
			return nil
		},
		now: time.Now,
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the first ping's panic did not reach its caller")
			}
		}()
		c.result(context.Background())
	}()
	next, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.result(next); err != nil || pings != 2 {
		t.Fatalf("the check after a ping that panicked = %v with %d pings in all, want nil from a ping of its own", err, pings)
	}
}

func TestTheEdgesPersonKeyCannotCollide(t *testing.T) {
	t.Parallel()
	a := edgePersonKey("bob@x.example:2001", "2400:1:2::/64")
	b := edgePersonKey("bob@x.example", "2001:2400:1:2::/64")
	if a == b {
		t.Fatalf("edgePersonKey gives one key, %q, for two different person and address pairs", a)
	}
	if edgePersonKey("bob@x.example", "2001:2400:1:2::/64") != b {
		t.Fatal("edgePersonKey gives one pair two keys")
	}
}
