package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
)

// armedClock is a clocktest.Fake that records the wall-clock instant of the most recent
// WithTimeout call since construction or resetArm, before delegating to the embedded Fake. Because
// the record is written before the Fake arms the timer, any observer that sees the timer in
// Fake.Armed() is guaranteed to see that arm's exact wall instant in armWall (not the later moment
// when the observer noticed it).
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

// startedTransport is an http.RoundTripper that records, for the first RoundTrip since
// construction or reset, the wall instant when RoundTrip began, the request context's deadline,
// and the wall instant when the response body first reached io.EOF or was closed.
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

// holdCallersTimeout holds an external caller to its own wall-clock deadline less the route bound
// the fake stands for. Each row's first caller to give up is another process in production
// (agent-secrets, Dispatch, an OAuth provider caller, or an edge listener) whose HTTP client
// timeout runs on its own wall clock with no broker event reaching it, while the broker's route
// bound runs on a clocktest.Fake that the test advances at once. While the fake stands in for the
// bound, the caller's own client timeout would otherwise still have nearly its whole wall-clock
// span left after the fake moves, hiding a broker that takes longer than the margin between bound
// and caller timeout to write its failure.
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
