package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	carriedHoldInterval = 4 * time.Second
	carriedHoldBound    = 3 * time.Second
	carriedValueTime    = 1500 * time.Millisecond
	carriedReadingLimit = 2 * time.Second
)

type carriedHoldReading struct {
	start time.Time
	done  chan time.Time
}

// watchReadingClock records the watch's actual start and when its connection and hold checks
// return. A timer firing is insufficient evidence that either check has returned.
type watchReadingClock struct {
	*clocktest.Fake
	readings chan carriedHoldReading
}

func (c *watchReadingClock) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	start := c.Now()
	ctx, cancel := c.Fake.WithTimeout(parent, d)
	if d != carriedHoldBound {
		return ctx, cancel
	}
	reading := carriedHoldReading{start: start, done: make(chan time.Time, 1)}
	c.readings <- reading
	return ctx, func() {
		cancel()
		reading.done <- c.Now()
	}
}

type carriedHoldValuesRead struct {
	start   time.Time
	release chan struct{}
	done    chan time.Time
}

type carriedHoldGrants struct {
	*fakeGrants
	clock *clocktest.Fake
	watch atomic.Bool
	reads chan carriedHoldValuesRead
}

func (g *carriedHoldGrants) AirlockValues(ctx context.Context, id string) (map[string]requests.AirlockSecret, string, error) {
	if g.watch.Load() {
		read := carriedHoldValuesRead{start: g.clock.Now(), release: make(chan struct{}), done: make(chan time.Time, 1)}
		g.reads <- read
		defer func() { read.done <- g.clock.Now() }()
		select {
		case <-read.release:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return g.fakeGrants.AirlockValues(ctx, id)
}

type carriedHoldWatch struct {
	*rig
	clock    *watchReadingClock
	grants   *carriedHoldGrants
	registry *metrics.Registry
	call     *heldCall
	member   *carriedCall
	origin   time.Time
}

func openCarriedHoldWatch(t *testing.T, clk *clocktest.Fake, gate *hold.Gate, origin time.Time) *carriedHoldWatch {
	t.Helper()
	if watchInterval != carriedHoldInterval || watchReadBound != carriedHoldBound {
		t.Fatalf("S13 watch interval and read bound = %v and %v, want 4s and 3s", watchInterval, watchReadBound)
	}
	watchClock := &watchReadingClock{Fake: clk, readings: make(chan carriedHoldReading, 1)}
	grants := &carriedHoldGrants{fakeGrants: newFakeGrants(), clock: clk, reads: make(chan carriedHoldValuesRead, 1)}
	grants.setConnection(workerPlaceholder, heldConnection())
	registry := metrics.New()
	r := newRig(t, Options{Grants: grants, Hold: gate, Clock: watchClock, CarriedCalls: NewCarriedCalls(registry), CarriedGrants: NewCarriedGrants(registry)})
	const path = "/v1/held/carried-hold"
	seen := make(chan string, 1)
	r.answerWith(func(_ http.ResponseWriter, req *http.Request, received proxyrulestest.Request) bool {
		if received.Path != path {
			return false
		}
		seen <- received.Header.Get("Authorization")
		<-req.Context().Done()
		return true
	})
	call := startHeld(r, r.client(workerPlaceholder), path, "Authorization", "Bearer "+workerPlaceholder)
	t.Cleanup(call.cancel)
	if got := testwait.Receive(t, "the upstream call to carry its released value", seen); got != "Bearer "+workerValue {
		t.Fatalf("upstream Authorization = %q, want the released value", got)
	}
	awaitCalls(t, registry, 1)
	member := testwait.Until(t, "the sole carried value call on the grant watch", func() (*carriedCall, bool) {
		r.proxy.carried.mu.Lock()
		defer r.proxy.carried.mu.Unlock()
		g := r.proxy.carried.watches[testGrantID]
		if g != nil && len(g.members) == 1 && g.carrying == 1 {
			for member := range g.members {
				return member, true
			}
		}
		return nil, false
	})
	grants.watch.Store(true)
	t.Logf("%s: one open call sent the released value at %v from the origin", r.protocol, clk.Now().Sub(origin))
	return &carriedHoldWatch{r, watchClock, grants, registry, call, member, origin}
}

// read advances one real watch tick. When a Dispatch answer is armed, its server has already
// computed the response before it waits. An unexpired cache hit also completes the watch read,
// which lets the note control reach the deadline without waiting for a request it never sent.
func (w *carriedHoldWatch) read(t *testing.T, start time.Time, dispatch *projectaccesstest.Server, answerAfter time.Duration) time.Time {
	t.Helper()
	var answering <-chan time.Time
	var reply chan struct{}
	if dispatch != nil {
		started := make(chan time.Time, 1)
		answering, reply = started, make(chan struct{})
		dispatch.WhileOnItsWay(holdPerson, func() {
			started <- w.clock.Now()
			select {
			case <-reply:
			case <-t.Context().Done():
			}
		})
	}

	w.clock.AwaitArmedAt(t, "the real four-second watch tick", start)
	// A policy version change forces a real value read, even while the cached value is fresh.
	w.grants.setPolicyVersion(start.String())
	w.clock.Set(start)
	reading := testwait.Receive(t, "the watch to start a three-second bound", w.clock.readings)
	if !reading.start.Equal(start) {
		t.Fatalf("watch started at %v from the origin, want %v", reading.start.Sub(w.origin), start.Sub(w.origin))
	}
	values := testwait.Receive(t, "the watch's value read to start", w.grants.reads)
	var checksEnd, answerStart, answerSent time.Time
	if answering != nil {
		ctx := testwait.Context(t)
		select {
		case answerStart = <-answering:
		case checksEnd = <-reading.done:
		case <-ctx.Done():
			t.Fatalf("neither Dispatch nor the hold check completed its read at %v: %v", start.Sub(w.origin), ctx.Err())
		}
	}
	w.clock.Set(values.start.Add(carriedValueTime))
	close(values.release)
	valuesEnd := testwait.Receive(t, "the watch's 1.5-second value read to return", values.done)
	// The values goroutine publishes its result after AirlockValues returns. Its grant can leave
	// the watch at the cut, so keep the grant entry and observe its flag under the watch lock.
	g := w.member.handled
	testwait.Until(t, "the watch to finish checking the values", func() (struct{}, bool) {
		w.proxy.carried.mu.Lock()
		defer w.proxy.carried.mu.Unlock()
		return struct{}{}, !g.readingValues
	})
	if !answerStart.IsZero() {
		w.clock.Set(answerStart.Add(answerAfter))
		answerSent = w.clock.Now()
		close(reply)
	}
	if checksEnd.IsZero() {
		checksEnd = testwait.Receive(t, "the watch to finish its connection and hold checks", reading.done)
	}

	cut := whyEnded(w.proxy, w.member)
	var cutAt time.Time
	var commandAnswer called
	if cut != nil {
		commandAnswer = testwait.Receive(t, "the caller's carried request to end", w.call.done)
		awaitCalls(t, w.registry, 0)
		cutAt = w.clock.Now()
	}
	end := w.clock.Now()
	offset := func(at time.Time) string {
		if at.IsZero() {
			return "none"
		}
		return at.Sub(w.origin).String()
	}
	t.Logf("%s watch from origin: start=%s checks_end=%s values=%s..%s Dispatch_answer=%s..%s cut=%s end=%s elapsed=%v outcome=%+v",
		w.protocol, offset(reading.start), offset(checksEnd), offset(values.start), offset(valuesEnd),
		offset(answerStart), offset(answerSent), offset(cutAt), offset(end), end.Sub(reading.start), cut)
	if elapsed := end.Sub(reading.start); elapsed > carriedReadingLimit {
		t.Fatalf("whole-reading premise broken: reading at %v from the origin took %v, want at most 2s including the hold check, values and cut", start.Sub(w.origin), elapsed)
	}
	if cut != nil {
		w.requireHoldCut(t, cut, commandAnswer)
	}
	if cut == nil {
		stillOpen(t, "after a whole reading without a hold cut", []*heldCall{w.call})
	}
	return cutAt
}

func (w *carriedHoldWatch) requireHoldCut(t *testing.T, cut *cutCall, got called) {
	t.Helper()
	if cut.status != http.StatusForbidden || cut.code != "MEMBERSHIP_HELD" || cut.why != adaHeld {
		t.Fatalf("watch cut = %d %s %q, want 403 MEMBERSHIP_HELD for %s", cut.status, cut.code, cut.why, holdPerson)
	}
	if cause := context.Cause(w.member.r.Context()); cause != cut {
		t.Fatalf("carried request's cancellation cause = %v, want the watch's membership hold cut", cause)
	}
	if lines := w.logs.cuts(); len(lines) != 1 || lines[0].fields["answer_id"] != w.member.id ||
		lines[0].fields["grant"] != testGrantID || lines[0].fields["status"] != int64(http.StatusForbidden) ||
		lines[0].fields["reason"] != adaHeld {
		t.Fatalf("watch cut logs = %+v, want one 403 membership hold log for answer %s", lines, w.member.id)
	}
	if got.answer != nil {
		code := got.answer.Header.Get(codeHeader)
		if got.err != nil || got.answer.StatusCode != http.StatusForbidden || code != "MEMBERSHIP_HELD" || !strings.Contains(got.body, adaHeld) {
			t.Fatalf("carried call answered %d %s %q (%v), want 403 MEMBERSHIP_HELD for %s", got.answer.StatusCode, code, got.body, got.err, holdPerson)
		}
		return
	}
	// The cut can close the HTTP/1.1 connection or reset the HTTP/2 stream before the
	// refusal reaches the caller. The typed cause and matching log above identify that cut.
	if w.protocol == protocolHTTP1 && (errors.Is(got.err, io.EOF) || errors.Is(got.err, io.ErrUnexpectedEOF)) {
		return
	}
	var reqErr *url.Error
	if w.protocol == protocolH2 && errors.As(got.err, &reqErr) {
		// net/http's bundled HTTP/2 transport does not export its stream error type.
		message := reqErr.Err.Error()
		if strings.HasPrefix(message, "stream error: stream ID ") &&
			(strings.HasSuffix(message, "; CANCEL; received from peer") || strings.HasSuffix(message, "; INTERNAL_ERROR; received from peer")) {
			return
		}
	}
	t.Fatalf("carried %s call ended with %v, want the hold refusal or its transport teardown", w.protocol, got.err)
}

func carriedHoldAccess(t *testing.T, clk *clocktest.Fake, dispatch *projectaccesstest.Server, transport http.RoundTripper) (*projectaccess.Client, *hold.Gate, *store.Store) {
	t.Helper()
	st := storetest.Open(t)
	access := projectaccess.New(dispatch.URL, dispatch.Account, &http.Client{Transport: transport})
	access.UseClock(clk.Now)
	access.Keep(st, slog.New(slog.DiscardHandler), nil)
	return access, hold.New(hold.Config{Access: access, Now: clk.Now, Clock: clk, AskTimeout: holdAsk}), st
}

func TestANoteForAHoldEndsAnOpenCarriedCallInTime(t *testing.T) {
	start := time.Now()
	clk := clocktest.New(start)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	access, gate, st := carriedHoldAccess(t, clk, dispatch, http.DefaultTransport)
	watch := openCarriedHoldWatch(t, clk, gate, start)
	first := start.Add(carriedHoldInterval)
	if cut := watch.read(t, first, nil, 0); !cut.IsZero() {
		t.Fatal("the call ended before the note")
	}
	if err := access.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Millisecond)
	noteAt := clk.Now()
	deadline := noteAt.Add(10 * time.Second)
	before := dispatch.Calls()
	dispatch.SetHeld(holdPerson, true)
	dispatch.SetDown(true)
	if err := oauthstore.New(st.Pool).EndLost(testwait.Context(t), []wire.AccessLoss{{
		ID: "01a27f00-a000-7000-8000-000000000002", Person: holdPerson, Held: true, RecordedAt: noteAt,
	}}); err != nil {
		t.Fatalf("apply the hold note: %v", err)
	}
	t.Logf("hold note arrived %v after the preceding whole reading, with Dispatch unavailable and the earlier not-held answer still young", time.Millisecond)
	for next := first.Add(carriedHoldInterval); !next.After(deadline); next = next.Add(carriedHoldInterval) {
		if cut := watch.read(t, next, dispatch, carriedValueTime); !cut.IsZero() {
			if cut.After(deadline) {
				t.Fatalf("MEMBERSHIP_HELD cut %v after the hold note, want at most 10s", cut.Sub(noteAt))
			}
			if after := dispatch.Calls(); after == before {
				t.Fatal("the watch cut the call without asking Dispatch again after the note moved the person's count")
			}
			return
		}
	}
	t.Fatalf("no MEMBERSHIP_HELD cut within 10s of the hold note while the not-held answer was still young; Dispatch was asked %d times after the note", dispatch.Calls()-before)
}

func TestACarriedCallWithNoNoteIsCutByRPlusSixtySecondsOnS13sWatch(t *testing.T) {
	// Keep fake deadlines ahead of the wall clock for the real database and HTTP transport.
	refresh := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Minute)
	lastAsk := refresh.Add(15*time.Second - time.Millisecond)
	expires := refresh.Add(45*time.Second - time.Millisecond)
	deadline := refresh.Add(60 * time.Second)
	clk := clocktest.New(refresh.Add(-15*time.Second - time.Millisecond))
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	// Another Dispatch process can still answer from its overlapping not-held snapshot for the
	// question begun just before R+15. Only that question goes to this copy.
	overlap := projectaccesstest.NewServer(t, nil, map[string]string{holdPerson: projectaccess.MemberFull})
	overlap.SetNotHeldUntil(holdPerson, expires)
	overlapURL, err := url.Parse(overlap.URL)
	if err != nil {
		t.Fatal(err)
	}
	access, gate, _ := carriedHoldAccess(t, clk, dispatch, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if clk.Now().Equal(lastAsk) {
			copy := r.Clone(r.Context())
			copy.URL.Host, copy.Host = overlapURL.Host, overlapURL.Host
			copy.Header.Set("Authorization", "Bearer "+overlap.Token)
			r = copy
		}
		return http.DefaultTransport.RoundTrip(r)
	}))
	if got := gate.Decide(t.Context(), holdPerson); got.Kind != hold.Served {
		t.Fatalf("before the refresh the person was %+v, want served", got)
	}
	joined := refresh.Add(-time.Second - time.Millisecond)
	clk.Set(joined)
	watch := openCarriedHoldWatch(t, clk, gate, refresh)
	clk.Set(refresh)
	dispatch.SetHeld(holdPerson, true)
	t.Logf("at R the refresh began and Dispatch holds the person without sending a note; one overlapping not-held answer is available for the ask at R+%v", lastAsk.Sub(refresh))

	for next := joined.Add(carriedHoldInterval); !next.After(deadline); next = next.Add(carriedHoldInterval) {
		var answer *projectaccesstest.Server
		var replyAfter time.Duration
		if next.Equal(lastAsk) {
			answer = overlap
			replyAfter = carriedValueTime
		} else if !next.Before(expires) {
			answer = dispatch
			replyAfter = 1500 * time.Millisecond
		}
		cut := watch.read(t, next, answer, replyAfter)
		if !cut.IsZero() {
			if next.Before(expires) {
				t.Fatalf("the call cut at R+%v before the last usable not-held answer expired", cut.Sub(refresh))
			}
			if cut.After(deadline) {
				t.Fatalf("MEMBERSHIP_HELD cut at R+%v, after R+60s", cut.Sub(refresh))
			}
			return
		}
		if next.Before(expires) && next.Add(carriedHoldInterval).After(expires) {
			clk.Set(expires.Add(-time.Millisecond))
			got, err := access.Person(projectaccess.CachedOnly(t.Context()), holdPerson)
			if err != nil || got.Held || !got.AskedAt.Equal(lastAsk) || !got.NotHeldUntil.Equal(expires) || overlap.Calls() != 1 {
				t.Fatalf("just before R+45s: want the sole overlapping not-held answer asked at R+%v and usable until R+%v, got %+v (%v), overlap calls=%d", lastAsk.Sub(refresh), expires.Sub(refresh), got, err, overlap.Calls())
			}
			clk.Set(expires)
			if _, err := access.Person(projectaccess.CachedOnly(t.Context()), holdPerson); !errors.Is(err, projectaccess.ErrNotCached) {
				t.Fatalf("the last not-held answer did not leave the cache at R+%v: %v", expires.Sub(refresh), err)
			}
			t.Logf("the last not-held answer was usable at R+%v and expired at R+%v", expires.Add(-time.Millisecond).Sub(refresh), expires.Sub(refresh))
		}
	}
	t.Fatal("the live carried call received no MEMBERSHIP_HELD cut by R+60s without a note")
}
