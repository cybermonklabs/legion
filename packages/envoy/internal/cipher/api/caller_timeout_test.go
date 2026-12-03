package api_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// armedClock is a clocktest.Fake that records the wall-clock instant and the fake deadline of the
// most recent WithTimeout call since construction or resetArm, before delegating to the embedded
// Fake. Because the record is written before the Fake arms the timer, any observer that sees the
// timer in Fake.Armed() is guaranteed to see that arm's exact wall instant in armWall (not the
// later moment when the observer noticed it).
type armedClock struct {
	*clocktest.Fake

	mu       sync.Mutex
	armed    bool
	wall     time.Time
	deadline time.Time
}

var (
	_ clock.Clock    = (*armedClock)(nil)
	_ clock.Timeouts = (*armedClock)(nil)
)

// newArmedClock builds an armedClock standing at t until moved.
func newArmedClock(t time.Time) *armedClock {
	return &armedClock{Fake: clocktest.New(t)}
}

// WithTimeout records the wall instant and armed deadline on the fake before arming the timer on
// the embedded Fake.
func (c *armedClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	c.wall = time.Now()
	c.deadline = c.Fake.Now().Add(d)
	c.armed = true
	c.mu.Unlock()
	return c.Fake.WithTimeout(ctx, d)
}

// resetArm clears any previously recorded WithTimeout arm before the next request begins.
func (c *armedClock) resetArm() {
	c.mu.Lock()
	c.armed = false
	c.wall = time.Time{}
	c.deadline = time.Time{}
	c.mu.Unlock()
}

// armWall reports the wall-clock instant when WithTimeout was last called since construction or
// resetArm.
func (c *armedClock) armWall() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall, c.armed
}

// armDeadline reports the fake-clock deadline of the last WithTimeout call since construction or
// resetArm.
func (c *armedClock) armDeadline() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline, c.armed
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

// reset clears the recorded start, deadline and done instants before the next request begins.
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

// RoundTrip delegates to base (http.DefaultTransport when nil), noting start and deadline on the
// first call since construction or reset and wrapping resp.Body so the first io.EOF or Close
// records doneAt.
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

// started reports the start wall instant and request context deadline recorded by the first
// RoundTrip since construction or reset.
func (t *startedTransport) started() (start, deadline time.Time, hasDeadline bool, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.start, t.deadline, t.hasDeadline, t.hasStart
}

// done reports the wall instant when the first RoundTrip's response body first reached io.EOF or
// was closed.
func (t *startedTransport) done() (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.doneAt, t.hasDone
}

// doneBody wraps a response body so that the first Read returning io.EOF or Close call records the
// completion instant once.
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

// holdCallersTimeout is the one wall-clock span these route-bound tests allow, under R2 ("Where
// none of these reaches the code, the test holds a span through one named function that says why")
// and R4 ("Time in the test process belongs to the test") of dispatch://INFRA-3149/spec:
//
// Each row's first caller to give up is another process in production (agent-secrets, Dispatch, an
// OAuth provider caller, or an edge listener) whose HTTP client timeout runs on its own wall clock
// with no broker event reaching it, while the broker's route bound runs on a clocktest.Fake that
// the test advances at once. While the fake stands in for the bound, the caller's own client
// timeout would otherwise still have nearly its whole wall-clock span left after the fake moves,
// hiding a broker that takes longer than the margin between bound and caller timeout to write its
// failure. holdCallersTimeout holds the caller to its own deadline on the wall clock less the
// bound the fake stands for: passBound arms a time.AfterFunc for the remaining margin
// (deadline - armAt - bound) before advancing the fake, cancelling giveUp if the broker's answer
// does not finish in time, and ended checks that the caller read the whole answer before that
// adjusted deadline (done - waited + bound <= deadline).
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

// newCallersTimeout prepares a caller-deadline guard for one request whose RoundTrip began at
// start with context deadline deadline, and whose caller can be cancelled via giveUp.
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

// passBound accounts for bound passing on fake, armed at wall instant armAt: it computes the wall
// time still left of the caller's deadline after the bound (deadline - armAt - bound), cancels
// giveUp and fails the test synchronously before moving fake if nothing is left, and otherwise
// arms a time.AfterFunc(left, giveUp) first and only then advances fake by bound.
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

// armWallOnly holds a row that moves no fake bound to its caller's wall-clock deadline directly,
// cancelling giveUp immediately if deadline has already passed or at deadline via time.AfterFunc.
func (h *holdCallersTimeout) armWallOnly() {
	h.t.Helper()
	left := time.Until(h.deadline)
	if left <= 0 {
		h.giveUp()
		return
	}
	h.timer = time.AfterFunc(left, h.giveUp)
}

// ended stops any armed timer and verifies that the caller finished reading the answer (at wall
// instant done) on or before its deadline, accounting for the bound passed on the fake clock
// (done - waited + bound <= deadline) when passBound ran.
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
