package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type armedClock struct {
	*clocktest.Fake

	mu    sync.Mutex
	armed bool
	wall  time.Time
}

var (
	_ clock.Clock    = (*armedClock)(nil)
	_ clock.Timeouts = (*armedClock)(nil)
)

func newArmedClock(t time.Time) *armedClock {
	return &armedClock{Fake: clocktest.New(t)}
}

func (c *armedClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	c.wall = time.Now()
	c.armed = true
	c.mu.Unlock()
	return c.Fake.WithTimeout(ctx, d)
}

func (c *armedClock) resetArm() {
	c.mu.Lock()
	c.armed = false
	c.wall = time.Time{}
	c.mu.Unlock()
}

func (c *armedClock) armWall() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall, c.armed
}

type startedTransport struct {
	base http.RoundTripper

	mu          sync.Mutex
	gen         uint64
	hasStart    bool
	start       time.Time
	deadline    time.Time
	hasDeadline bool
	hasDone     bool
	doneAt      time.Time
}

func newStartedTransport(base http.RoundTripper) *startedTransport {
	return &startedTransport{base: base}
}

func (t *startedTransport) reset() {
	t.mu.Lock()
	t.gen++
	t.hasStart = false
	t.start = time.Time{}
	t.deadline = time.Time{}
	t.hasDeadline = false
	t.hasDone = false
	t.doneAt = time.Time{}
	t.mu.Unlock()
}

func (t *startedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	gen := t.gen
	first := !t.hasStart
	if first {
		t.hasStart = true
		t.start = time.Now()
		t.deadline, t.hasDeadline = req.Context().Deadline()
	}
	t.mu.Unlock()

	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if !first || err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &doneBody{
		ReadCloser: resp.Body,
		note: func() {
			t.noteDone(gen)
		},
	}
	return resp, nil
}

func (t *startedTransport) noteDone(gen uint64) {
	t.mu.Lock()
	if t.gen == gen && !t.hasDone {
		t.hasDone = true
		t.doneAt = time.Now()
	}
	t.mu.Unlock()
}

func (t *startedTransport) started() (start, deadline time.Time, hasDeadline bool, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.start, t.deadline, t.hasDeadline, t.hasStart
}

func (t *startedTransport) done() (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.doneAt, t.hasDone
}

type doneBody struct {
	io.ReadCloser
	once sync.Once
	note func()
}

func (b *doneBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.once.Do(b.note)
	}
	return n, err
}

func (b *doneBody) Close() error {
	b.once.Do(b.note)
	return b.ReadCloser.Close()
}

type holdCallersTimeout struct {
	t        *testing.T
	caller   string
	start    time.Time
	deadline time.Time
	giveUp   context.CancelFunc

	timer  *time.Timer
	passed bool
	waited time.Duration
	bound  time.Duration
}

func newCallersTimeout(t *testing.T, caller string, start, deadline time.Time, giveUp context.CancelFunc) *holdCallersTimeout {
	t.Helper()
	h := &holdCallersTimeout{
		t:        t,
		caller:   caller,
		start:    start,
		deadline: deadline,
		giveUp:   giveUp,
	}
	t.Cleanup(h.stop)
	return h
}

func (h *holdCallersTimeout) stop() {
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
}

func (h *holdCallersTimeout) passBound(fake *clocktest.Fake, bound time.Duration, armAt time.Time) {
	h.t.Helper()
	left := h.deadline.Sub(armAt) - bound
	if left <= 0 {
		h.giveUp()
		h.t.Fatalf("%s: no caller timeout left after route bound %s (left=%s, start=%s, deadline=%s, armAt=%s)",
			h.caller, bound, left, h.start.Format(time.RFC3339Nano), h.deadline.Format(time.RFC3339Nano), armAt.Format(time.RFC3339Nano))
	}
	advanceStart := time.Now()
	h.waited = advanceStart.Sub(armAt)
	h.bound = bound
	h.passed = true
	h.timer = time.AfterFunc(left, h.giveUp)
	fake.Advance(bound)
}

func (h *holdCallersTimeout) armWallOnly() {
	h.t.Helper()
	left := time.Until(h.deadline)
	if left <= 0 {
		h.giveUp()
		return
	}
	h.timer = time.AfterFunc(left, h.giveUp)
}

func (h *holdCallersTimeout) ended(done time.Time) {
	h.t.Helper()
	h.stop()
	if h.passed {
		if effective := done.Add(-h.waited + h.bound); effective.After(h.deadline) {
			h.t.Fatalf("%s: caller read answer past its deadline (effective=%s > deadline=%s; done=%s, waited=%s, bound=%s)",
				h.caller, effective.Format(time.RFC3339Nano), h.deadline.Format(time.RFC3339Nano),
				done.Format(time.RFC3339Nano), h.waited, h.bound)
		}
		return
	}
	if done.After(h.deadline) {
		h.t.Fatalf("%s: caller read answer past its deadline (done=%s > deadline=%s)",
			h.caller, done.Format(time.RFC3339Nano), h.deadline.Format(time.RFC3339Nano))
	}
}
