package accesslog

import (
	"bufio"
	"context"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// observedSeries is what a histogram holds for one label set: its count and its sum.
type observedSeries struct {
	count int64
	sum   float64
}

// requestSeries reads the series of RequestDurationMetric labelled method, route and code from
// registry's exposition text, and whether the text holds it at all.
func requestSeries(t *testing.T, registry *metrics.Registry, method, route, code string) (observedSeries, bool) {
	t.Helper()
	return readObservedSeries(t, registry, RequestDurationMetric, `{method="`+method+`",route="`+route+`",code="`+code+`"}`)
}

// readObservedSeries reads one label set's count and sum from the histogram's exposition text.
func readObservedSeries(t *testing.T, registry *metrics.Registry, metric, labels string) (observedSeries, bool) {
	t.Helper()
	var series observedSeries
	found := false
	for line := range strings.SplitSeq(string(registry.Text(metric)), "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		switch name {
		case metric + "_count" + labels:
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the count line %q: %v", line, err)
			}
			series.count, found = count, true
		case metric + "_sum" + labels:
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sum line %q: %v", line, err)
			}
			series.sum = sum
		}
	}
	return series, found
}

// requireObserved fails unless the series labelled method, route and code holds exactly one
// observation of seconds.
func requireObserved(t *testing.T, registry *metrics.Registry, method, route, code string, seconds float64) {
	t.Helper()
	series, found := requestSeries(t, registry, method, route, code)
	if !found || series.count != 1 || math.Abs(series.sum-seconds) > 1e-9 {
		t.Fatalf("%s %s %s: series found %v with count %d and sum %g, want one observation of %g s\n%s",
			method, route, code, found, series.count, series.sum, seconds, registry.Text(RequestDurationMetric))
	}
}

// slowWriter is a response writer whose every Write takes per on clock, as a slow client's does.
type slowWriter struct {
	*httptest.ResponseRecorder
	clock *clocktest.Fake
	per   time.Duration
}

func (w *slowWriter) Write(body []byte) (int, error) {
	w.clock.Advance(w.per)
	return w.ResponseRecorder.Write(body)
}

// hijackable is a response writer that hands a websocket upgrade one end of a pipe.
type hijackable struct {
	*httptest.ResponseRecorder
}

func (hijackable) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	server, client := net.Pipe()
	_ = client.Close()
	return server, bufio.NewReadWriter(bufio.NewReader(server), bufio.NewWriter(server)), nil
}

// observedRig is an observer on a registry of its own over a fake clock, mounted methods GET
// and POST.
type observedRig struct {
	registry *metrics.Registry
	clock    *clocktest.Fake
	observer *Observer
}

func newObservedRig() observedRig {
	registry := metrics.New()
	return observedRig{
		registry: registry,
		clock:    clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
		observer: NewObserver(registry, []string{http.MethodGet, http.MethodPost}),
	}
}

// serve serves request through route's line, observed, on w.
func (rig observedRig) serve(w http.ResponseWriter, request *http.Request, route string, handler http.HandlerFunc) {
	Observed(rig.observer, HandlerOn(route, handler, rig.clock, nil)).ServeHTTP(w, request)
}

// TestAPrioritiesReadThatFailsIsTimedUnderItsForm holds that a failure still uses the form
// the handler chose and the status class and time in the route's own series.
func TestAPrioritiesReadThatFailsIsTimedUnderItsForm(t *testing.T) {
	rig := newObservedRig()
	const route = "/api/v2/priorities"
	w := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock, per: 10 * time.Millisecond}
	rig.serve(w, httptest.NewRequest(http.MethodGet, route+"?limit=0", nil), route, func(w http.ResponseWriter, r *http.Request) {
		NotePrioritiesForm(r.Context(), PrioritiesV2, PrioritiesSummary)
		rig.clock.Advance(20 * time.Millisecond)
		http.Error(w, "could not read priorities", http.StatusServiceUnavailable)
		rig.clock.Advance(time.Second)
	})

	requireObserved(t, rig.registry, http.MethodGet, route, "5xx", 0.03)
	const labels = `{api="v2",form="summary",code="5xx"}`
	form, found := readObservedSeries(t, rig.registry, PrioritiesRequestDurationMetric, labels)
	request, _ := requestSeries(t, rig.registry, http.MethodGet, route, "5xx")
	if !found || form != request {
		t.Fatalf("priorities %s: found %t with count %d and sum %g s, want %d and %g s",
			labels, found, form.count, form.sum, request.count, request.sum)
	}
}

// The state table of the request series (envoy_dispatch_http_request_duration_seconds): each
// answered request is observed once, a reply at the end of its last write and a response that
// streams at its first byte, before it ends, on the clock its line reads; the labels stay
// bounded. Every moment is one the row moves the fake clock to, and a streaming row holds its
// handler on a barrier while it reads the series, so nothing here sleeps.
func TestEachAnsweredRequestIsObservedOnceAtItsBoundary(t *testing.T) {
	t.Run("a reply is timed to the end of its last write, not to its handler's return", func(t *testing.T) {
		rig := newObservedRig()
		w := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock, per: 10 * time.Millisecond}
		rig.serve(w, httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(30 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`)) // ends at t+40 ms
			rig.clock.Advance(10 * time.Millisecond)
		})
		requireObserved(t, rig.registry, http.MethodGet, "/r", "2xx", 0.04)
	})
	t.Run("a 304 with no body is timed to its header", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(20 * time.Millisecond)
			w.WriteHeader(http.StatusNotModified)
			rig.clock.Advance(10 * time.Millisecond)
		})
		requireObserved(t, rig.registry, http.MethodGet, "/r", "3xx", 0.02)
	})
	for _, refusal := range []struct {
		name   string
		status int
		code   string
	}{{"a 404", http.StatusNotFound, "4xx"}, {"a 503", http.StatusServiceUnavailable, "5xx"}} {
		t.Run(refusal.name+" is a "+refusal.code, func(t *testing.T) {
			rig := newObservedRig()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(w http.ResponseWriter, _ *http.Request) {
				rig.clock.Advance(5 * time.Millisecond)
				http.Error(w, "no", refusal.status)
			})
			requireObserved(t, rig.registry, http.MethodGet, "/r", refusal.code, 0.005)
		})
	}
	t.Run("a panic is a 5xx whatever its handler wrote", func(t *testing.T) {
		rig := newObservedRig()
		func() {
			defer func() { _ = recover() }()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				rig.clock.Advance(25 * time.Millisecond)
				panic(http.ErrAbortHandler)
			})
		}()
		requireObserved(t, rig.registry, http.MethodGet, "/r", "5xx", 0)
		if _, found := requestSeries(t, rig.registry, http.MethodGet, "/r", "2xx"); found {
			t.Fatalf("the panicked request was observed under 2xx too:\n%s", rig.registry.Text(RequestDurationMetric))
		}
	})
	t.Run("a request its client closed is a 4xx, as its line's 499", func(t *testing.T) {
		rig := newObservedRig()
		closed, cancel := context.WithCancel(context.Background())
		cancel()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(closed), "/r", func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(75 * time.Millisecond)
			if !ClosedByClient(w, context.Canceled) {
				t.Errorf("the closed request did not read as closed by its client")
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
		requireObserved(t, rig.registry, http.MethodGet, "/r", "4xx", 0.075)
	})
	t.Run("an event stream is timed to its first flush, before it ends", func(t *testing.T) {
		rig := newObservedRig()
		flushed, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/s", nil), "/s", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				rig.clock.Advance(10 * time.Millisecond)
				_ = http.NewResponseController(w).Flush()
				close(flushed)
				<-release
				rig.clock.Advance(60 * time.Second)
				_, _ = w.Write([]byte("event: end\ndata: {}\n\n"))
			})
		}()
		<-flushed
		requireObserved(t, rig.registry, http.MethodGet, "/s", "2xx", 0.01)
		close(release)
		<-done
		requireObserved(t, rig.registry, http.MethodGet, "/s", "2xx", 0.01)
	})
	t.Run("an upgrade is timed to its 101 and observed while its socket stays open", func(t *testing.T) {
		rig := newObservedRig()
		upgraded, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			rig.serve(hijackable{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, LiveSocketRoute, nil), LiveSocketRoute, func(w http.ResponseWriter, _ *http.Request) {
				rig.clock.Advance(5 * time.Millisecond)
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					close(upgraded)
					return
				}
				defer func() { _ = conn.Close() }()
				close(upgraded)
				<-release
				rig.clock.Advance(time.Hour)
			})
		}()
		<-upgraded
		requireObserved(t, rig.registry, http.MethodGet, LiveSocketRoute, "1xx", 0.005)
		close(release)
		<-done
		requireObserved(t, rig.registry, http.MethodGet, LiveSocketRoute, "1xx", 0.005)
	})
	t.Run("an unmatched path is route unmatched, and an unmounted method is other", func(t *testing.T) {
		rig := newObservedRig()
		for _, method := range []string{"BREW", http.MethodGet} {
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(method, "/api/v9/nothing", nil), "unmatched", func(w http.ResponseWriter, _ *http.Request) {
				rig.clock.Advance(time.Millisecond)
				http.NotFound(w, nil)
			})
		}
		requireObserved(t, rig.registry, OtherMethod, "unmatched", "4xx", 0.001)
		requireObserved(t, rig.registry, http.MethodGet, "unmatched", "4xx", 0.001)
		if text := string(rig.registry.Text(RequestDurationMetric)); strings.Contains(text, "BREW") {
			t.Fatalf("the series names the made-up method:\n%s", text)
		}
	})
	t.Run("a route that served nothing has no sample", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/served", nil), "/served", func(http.ResponseWriter, *http.Request) {})
		text := string(rig.registry.Text(RequestDurationMetric))
		if !strings.Contains(text, `route="/served"`) || strings.Contains(text, `route="/idle"`) {
			t.Fatalf("the series hold\n%s\nwant /served's alone", text)
		}
	})
	t.Run("a request no observer serves is timed by nothing", func(t *testing.T) {
		rig := newObservedRig()
		HandlerOn("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) }), rig.clock, nil).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		if text := string(rig.registry.Text(RequestDurationMetric)); strings.Contains(text, "_count") {
			t.Fatalf("an unobserved request was observed:\n%s", text)
		}
	})
}
