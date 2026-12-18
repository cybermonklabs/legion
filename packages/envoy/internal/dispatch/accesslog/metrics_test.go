package accesslog

import (
	"context"
	"log/slog"
	"math"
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

// prioritiesSeries reads the series of PrioritiesRequestDurationMetric labelled api, form and
// code from registry's exposition text, and whether the text holds it at all.
func prioritiesSeries(t *testing.T, registry *metrics.Registry, api, form, code string) (observedSeries, bool) {
	t.Helper()
	return readObservedSeries(t, registry, PrioritiesRequestDurationMetric, `{api="`+api+`",form="`+form+`",code="`+code+`"}`)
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

// requireObserved fails unless the series labelled api, form and code holds exactly one
// observation of seconds.
func requireObserved(t *testing.T, registry *metrics.Registry, api, form, code string, seconds float64) {
	t.Helper()
	series, found := prioritiesSeries(t, registry, api, form, code)
	if !found || series.count != 1 || math.Abs(series.sum-seconds) > 1e-9 {
		t.Fatalf("%s %s %s: series found %v with count %d and sum %g, want one observation of %g s\n%s",
			api, form, code, found, series.count, series.sum, seconds, registry.Text(PrioritiesRequestDurationMetric))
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

// observedRig is an observer on a registry of its own over a fake clock.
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
		observer: NewObserver(registry),
	}
}

// serve serves request through route's line, observed, on w. The line itself is no row's subject,
// so it goes nowhere.
func (rig observedRig) serve(w http.ResponseWriter, request *http.Request, route string, handler http.HandlerFunc) {
	Served(rig.observer, "", HandlerOn(route, handler, rig.clock, slog.New(slog.DiscardHandler))).ServeHTTP(w, request)
}

// read is handler as /api/v1's full priorities read: it notes that form, then runs handler.
func read(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		NotePrioritiesForm(r.Context(), PrioritiesV1, PrioritiesFull)
		handler(w, r)
	}
}

// TestAPrioritiesReadThatFailsIsTimedUnderItsForm holds that a read that fails is still observed
// under the form its handler noted before it read, at the end of its failure's write, under the
// failure's status class.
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

	requireObserved(t, rig.registry, "v2", "summary", "5xx", 0.03)
}

// The state table of the priorities series (PrioritiesRequestDurationMetric): each read whose
// handler noted its form is observed once, at the end of its reply's last write, or at its
// handler's return where it wrote nothing, on the clock its line reads, under the form it noted
// and its line's status class. Every moment is one the row moves the fake clock to, so nothing here
// sleeps.
func TestEachPrioritiesReadIsObservedOnceAtItsBoundary(t *testing.T) {
	t.Run("a reply is timed to the end of its last write, not to its handler's return", func(t *testing.T) {
		rig := newObservedRig()
		w := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock, per: 10 * time.Millisecond}
		rig.serve(w, httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(30 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`)) // ends at t+40 ms
			rig.clock.Advance(10 * time.Millisecond)
		}))
		requireObserved(t, rig.registry, "v1", "full", "2xx", 0.04)
	})
	t.Run("a 304 with no body is timed to its header", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(20 * time.Millisecond)
			w.WriteHeader(http.StatusNotModified)
			rig.clock.Advance(10 * time.Millisecond)
		}))
		requireObserved(t, rig.registry, "v1", "full", "3xx", 0.02)
	})
	t.Run("a handler that wrote nothing is timed to its return", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(http.ResponseWriter, *http.Request) {
			rig.clock.Advance(40 * time.Millisecond)
		}))
		requireObserved(t, rig.registry, "v1", "full", "2xx", 0.04)
	})
	for _, refusal := range []struct {
		name   string
		status int
		code   string
	}{{"a 404", http.StatusNotFound, "4xx"}, {"a 503", http.StatusServiceUnavailable, "5xx"}} {
		t.Run(refusal.name+" is a "+refusal.code, func(t *testing.T) {
			rig := newObservedRig()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
				rig.clock.Advance(5 * time.Millisecond)
				http.Error(w, "no", refusal.status)
			}))
			requireObserved(t, rig.registry, "v1", "full", refusal.code, 0.005)
		})
	}
	t.Run("a panic is a 5xx whatever its handler wrote", func(t *testing.T) {
		rig := newObservedRig()
		func() {
			defer func() { _ = recover() }()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				rig.clock.Advance(25 * time.Millisecond)
				panic(http.ErrAbortHandler)
			}))
		}()
		requireObserved(t, rig.registry, "v1", "full", "5xx", 0)
		if _, found := prioritiesSeries(t, rig.registry, "v1", "full", "2xx"); found {
			t.Fatalf("the panicked request was observed under 2xx too:\n%s", rig.registry.Text(PrioritiesRequestDurationMetric))
		}
	})
	t.Run("a request its client closed is a 4xx, as its line's 499", func(t *testing.T) {
		rig := newObservedRig()
		closed, cancel := context.WithCancel(context.Background())
		cancel()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(closed), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(75 * time.Millisecond)
			if !ClosedByClient(w, context.Canceled) {
				t.Errorf("the closed request did not read as closed by its client")
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		requireObserved(t, rig.registry, "v1", "full", "4xx", 0.075)
	})
	t.Run("each form is observed under its own labels", func(t *testing.T) {
		rig := newObservedRig()
		forms := []struct {
			api       prioritiesAPI
			form      PrioritiesForm
			apiLabel  string
			formLabel string
		}{
			{PrioritiesV1, PrioritiesFull, "v1", "full"},
			{PrioritiesV1, PrioritiesSummary, "v1", "summary"},
			{PrioritiesV2, PrioritiesFull, "v2", "full"},
			{PrioritiesV2, PrioritiesSummary, "v2", "summary"},
		}
		for i, noted := range forms {
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(_ http.ResponseWriter, r *http.Request) {
				NotePrioritiesForm(r.Context(), noted.api, noted.form)
				rig.clock.Advance(time.Duration(i+1) * time.Millisecond)
			})
		}
		for i, noted := range forms {
			requireObserved(t, rig.registry, noted.apiLabel, noted.formLabel, "2xx", float64(i+1)/1000)
		}
	})
	t.Run("a read of 300 ms is counted at the 300 ms bound, the read's limit", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(http.ResponseWriter, *http.Request) {
			rig.clock.Advance(300 * time.Millisecond)
		}))
		text := string(rig.registry.Text(PrioritiesRequestDurationMetric))
		for _, want := range []string{
			PrioritiesRequestDurationMetric + `_bucket{api="v1",form="full",code="2xx",le="0.25"} 0`,
			PrioritiesRequestDurationMetric + `_bucket{api="v1",form="full",code="2xx",le="0.3"} 1`,
		} {
			if !strings.Contains(text, want+"\n") {
				t.Errorf("the series lacks %q:\n%s", want, text)
			}
		}
	})
	t.Run("a request whose handler noted no form is not observed", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil), "/api/v1/whoami", func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(time.Millisecond)
			_, _ = w.Write([]byte("{}"))
		})
		if text := string(rig.registry.Text(PrioritiesRequestDurationMetric)); strings.Contains(text, "_count") {
			t.Fatalf("a request that noted no form was observed:\n%s", text)
		}
	})
	t.Run("a request no observer serves is timed by nothing", func(t *testing.T) {
		rig := newObservedRig()
		HandlerOn("/r", read(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) }), rig.clock, slog.New(slog.DiscardHandler)).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		if text := string(rig.registry.Text(PrioritiesRequestDurationMetric)); strings.Contains(text, "_count") {
			t.Fatalf("an unobserved request was observed:\n%s", text)
		}
	})
}
