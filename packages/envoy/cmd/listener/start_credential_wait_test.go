package main

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var heldOrigin = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

type heldWaits struct {
	fake    *clocktest.Fake
	reads   *heldReads
	running sync.WaitGroup
}

func (h *heldWaits) since() time.Duration { return h.fake.Now().Sub(heldOrigin) }

func (h *heldWaits) goStart(f func()) {
	h.running.Add(1)
	go func() {
		defer h.running.Done()
		f()
	}()
}

func (h *heldWaits) pending() (now time.Time, waits, reads []time.Time) {
	h.reads.mu.Lock()
	defer h.reads.mu.Unlock()
	now, armed := h.fake.Now(), h.fake.Armed()
	inFlight := slices.Clone(h.reads.armed)
	for _, deadline := range armed {
		if i := slices.IndexFunc(inFlight, deadline.Equal); i >= 0 {
			inFlight = slices.Delete(inFlight, i, i+1)
			reads = append(reads, deadline)
			continue
		}
		waits = append(waits, deadline)
	}
	return now, waits, reads
}

func (h *heldWaits) armed() *heldWait {
	now, waits, _ := h.pending()
	if len(waits) == 0 {
		return nil
	}
	return h.held(now, waits[0])
}

func (h *heldWaits) held(now, deadline time.Time) *heldWait {
	return &heldWait{at: now.Sub(heldOrigin), wait: deadline.Sub(now), fake: h.fake, deadline: deadline}
}

func (h *heldWaits) reading() string {
	now, waits, reads := h.pending()
	offsets := func(deadlines []time.Time) []time.Duration {
		counted := make([]time.Duration, 0, len(deadlines))
		for _, deadline := range deadlines {
			counted = append(counted, deadline.Sub(heldOrigin))
		}
		return counted
	}
	return fmt.Sprintf("the start's clock at %s, waits between tries due at %v, reads of the stream in flight due at %v", now.Sub(heldOrigin), offsets(waits), offsets(reads))
}

func (h *heldWaits) release(t *testing.T) {
	returned := make(chan struct{})
	go func() {
		h.running.Wait()
		close(returned)
	}()
	testwait.Until(t, "every connect of the held start to return once the test ended", func() (string, bool) {
		select {
		case <-returned:
			return "", true
		default:
		}
		h.fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[0], true
		})
		return h.reading(), false
	})
}

type heldWait struct {
	at, wait time.Duration
	fake     *clocktest.Fake
	deadline time.Time
}

func (w *heldWait) end() { w.fake.Set(w.deadline) }

func (w *heldWait) endsPast(mark time.Duration) bool { return w.at+w.wait > mark }

func heldNext[T any](t *testing.T, clock *heldWaits, returned <-chan T, what string) (w *heldWait, got T, returnedFirst bool) {
	t.Helper()
	testwait.Until(t, what+" to ask its clock for a wait between its tries or to return", func() (string, bool) {
		if w = clock.armed(); w != nil {
			return "", true
		}
		select {
		case got = <-returned:
			returnedFirst = true
			return "", true
		default:
			return clock.reading(), false
		}
	})
	return w, got, returnedFirst
}

func heldFinish[T any](t *testing.T, clock *heldWaits, returned <-chan T, what string, by time.Duration) (T, []time.Duration) {
	t.Helper()
	var waits []time.Duration
	for {
		w, got, done := heldNext(t, clock, returned, what)
		if done {
			if at := clock.since(); at > by {
				t.Fatalf("%s returned at %s on its clock, past %s, having waited %v since the test let it go on", what, at, by, waits)
			}
			return got, waits
		}
		waits = append(waits, w.wait)
		if w.endsPast(by) {
			t.Fatalf("%s had not returned by %s on its clock, having waited %v since the test let it go on", what, by, waits)
		}
		w.end()
	}
}

type heldReads struct {
	*clocktest.Fake
	mu    sync.Mutex
	armed []time.Time
}

func (c *heldReads) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline := c.Fake.Now().Add(d)
	read, cancel := c.Fake.WithDeadline(ctx, deadline)
	c.armed = append(c.armed, deadline)
	forget := sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if i := slices.IndexFunc(c.armed, deadline.Equal); i >= 0 {
			c.armed = slices.Delete(c.armed, i, i+1)
		}
	})
	return read, func() {
		cancel()
		forget()
	}
}

func heldStart(t *testing.T, seed string) (*natsStart, *heldWaits) {
	t.Helper()
	return heldStartWaiting(t, seed, listenerCredentialWait)
}

func heldStartWaiting(t *testing.T, seed string, wait time.Duration) (*natsStart, *heldWaits) {
	t.Helper()
	fake := clocktest.New(heldOrigin)
	clock := &heldWaits{fake: fake, reads: &heldReads{Fake: fake}}
	t.Cleanup(func() { clock.release(t) })
	start := newNATSStart(wait)
	start.clock = clock.reads
	start.extra = append(start.extra, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithStartClock(fake))
	return start, clock
}
