package accesslog

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type observedSeries struct {
	count int64
	sum   float64
}

func requestSeries(t *testing.T, registry *metrics.Registry, method, route, code string) (observedSeries, bool) {
	t.Helper()
	labels := `{method="` + method + `",route="` + route + `",code="` + code + `"}`
	var series observedSeries
	found := false
	for line := range strings.SplitSeq(string(registry.Text(RequestDurationMetric)), "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		switch name {
		case RequestDurationMetric + "_count" + labels:
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the count line %q: %v", line, err)
			}
			series.count, found = count, true
		case RequestDurationMetric + "_sum" + labels:
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("the sum line %q: %v", line, err)
			}
			series.sum = sum
		}
	}
	return series, found
}

func serverErrorCount(t *testing.T, registry *metrics.Registry, method, route string) (int64, bool) {
	t.Helper()
	series := ServerErrorsMetric + `{method="` + method + `",route="` + route + `"} `
	for line := range strings.SplitSeq(string(registry.Text(ServerErrorsMetric)), "\n") {
		if value, found := strings.CutPrefix(line, series); found {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the count line %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

func requireObserved(t *testing.T, registry *metrics.Registry, method, route, code string, seconds float64) {
	t.Helper()
	series, found := requestSeries(t, registry, method, route, code)
	if !found || series.count != 1 || math.Abs(series.sum-seconds) > 1e-9 {
		t.Fatalf("%s %s %s: series found %v with count %d and sum %g, want one observation of %g s\n%s",
			method, route, code, found, series.count, series.sum, seconds, registry.Text(RequestDurationMetric))
	}
	var wantErrors int64
	if code == "5xx" {
		wantErrors = 1
	}
	if got, _ := serverErrorCount(t, registry, method, route); got != wantErrors {
		t.Fatalf("%s %s %s: %d server errors counted, want %d\n%s", method, route, code, got, wantErrors, registry.Text(ServerErrorsMetric))
	}
}

type slowWriter struct {
	*httptest.ResponseRecorder
	clock *clocktest.Fake
	per   time.Duration
}

func (w *slowWriter) Write(body []byte) (int, error) {
	w.clock.Advance(w.per)
	return w.ResponseRecorder.Write(body)
}

type hijackable struct {
	*httptest.ResponseRecorder
}

func (hijackable) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	server, client := net.Pipe()
	_ = client.Close()
	return server, bufio.NewReadWriter(bufio.NewReader(server), bufio.NewWriter(server)), nil
}

type readerFromWriter struct{ *httptest.ResponseRecorder }

func (w readerFromWriter) ReadFrom(source io.Reader) (int64, error) {
	return io.Copy(w.ResponseRecorder, source)
}

type slowSource struct {
	clock *clocktest.Fake
	delay time.Duration
	body  []byte
	err   error
}

func (s *slowSource) Read(p []byte) (int, error) {
	s.clock.Advance(s.delay)
	s.delay = 0
	if s.err != nil {
		return 0, s.err
	}
	if len(s.body) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.body)
	s.body = s.body[n:]
	return n, nil
}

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
		observer: NewObserver(registry, []TimedRoute{{Method: http.MethodGet, Pattern: "/r"}, {Method: http.MethodPost, Pattern: "/r"}}),
	}
}

func (rig observedRig) serve(w http.ResponseWriter, request *http.Request, route string, handler http.HandlerFunc) {
	HandlerOn(route, handler, rig.clock, nil, nil).ServeHTTP(w, request.WithContext(WithObserver(request.Context(), rig.observer)))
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
			_, _ = w.Write([]byte(`{"ok":true}`))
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
	t.Run("a panic after its client closed stays a 4xx rather than a server fault", func(t *testing.T) {
		rig := newObservedRig()
		closed, cancel := context.WithCancel(context.Background())
		cancel()
		func() {
			defer func() { _ = recover() }()
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(closed), "/r", func(w http.ResponseWriter, _ *http.Request) {
				rig.clock.Advance(75 * time.Millisecond)
				if !ClosedByClient(w, context.Canceled) {
					t.Errorf("the closed request did not read as closed by its client")
				}
				w.WriteHeader(http.StatusInternalServerError)
				panic(http.ErrAbortHandler)
			})
		}()
		requireObserved(t, rig.registry, http.MethodGet, "/r", "4xx", 0.075)
		if _, found := requestSeries(t, rig.registry, http.MethodGet, "/r", "5xx"); found {
			t.Fatalf("the client-closed request was observed as a server fault:\n%s", rig.registry.Text(RequestDurationMetric))
		}
	})
	t.Run("an event stream is timed to its first flush, before it ends", func(t *testing.T) {
		rig := newObservedRig()
		flushed, released, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		t.Cleanup(func() {
			release()
			testwait.Receive(t, "the event stream's handler to return", done)
		})
		go func() {
			defer close(done)
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/s", nil), "/s", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				rig.clock.Advance(10 * time.Millisecond)
				_ = http.NewResponseController(w).Flush()
				close(flushed)
				<-released
				rig.clock.Advance(60 * time.Second)
				_, _ = w.Write([]byte("event: end\ndata: {}\n\n"))
			})
		}()
		testwait.Receive(t, "the event stream's first flush", flushed)
		requireObserved(t, rig.registry, http.MethodGet, "/s", "2xx", 0.01)
		release()
		testwait.Receive(t, "the event stream's handler to return", done)
		requireObserved(t, rig.registry, http.MethodGet, "/s", "2xx", 0.01)
	})
	t.Run("an upgrade is timed to its 101 and observed while its socket stays open", func(t *testing.T) {
		rig := newObservedRig()
		upgraded, released, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		t.Cleanup(func() {
			release()
			testwait.Receive(t, "the upgrade's handler to return", done)
		})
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
				<-released
				rig.clock.Advance(time.Hour)
			})
		}()
		testwait.Receive(t, "the upgrade's hijack", upgraded)
		requireObserved(t, rig.registry, http.MethodGet, LiveSocketRoute, "1xx", 0.005)
		release()
		testwait.Receive(t, "the upgrade's handler to return", done)
		requireObserved(t, rig.registry, http.MethodGet, LiveSocketRoute, "1xx", 0.005)
	})
	t.Run("an attachment through the server's own copy is timed to its source's first byte", func(t *testing.T) {
		rig := newObservedRig()
		source := &slowSource{clock: rig.clock, delay: 100 * time.Millisecond, body: []byte("\x89PNG not really")}
		rig.serve(readerFromWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/f", nil), "/f", func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(5 * time.Millisecond)
			w.Header().Set("Content-Disposition", `attachment; filename="picture.png"`)
			if _, err := io.Copy(w, source); err != nil {
				t.Errorf("copy the attachment: %v", err)
			}
			rig.clock.Advance(time.Second)
		})
		requireObserved(t, rig.registry, http.MethodGet, "/f", "2xx", 0.105)
	})
	t.Run("an attachment whose source fails before its first byte is a 5xx, not a 2xx", func(t *testing.T) {
		rig := newObservedRig()
		source := &slowSource{clock: rig.clock, delay: 20 * time.Millisecond, err: errors.New("the store cut the read")}
		func() {
			defer func() { _ = recover() }()
			rig.serve(readerFromWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/f", nil), "/f", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Disposition", "attachment")
				if _, err := io.Copy(w, source); err != nil {
					panic(http.ErrAbortHandler)
				}
			})
		}()
		requireObserved(t, rig.registry, http.MethodGet, "/f", "5xx", 0.02)
		if _, found := requestSeries(t, rig.registry, http.MethodGet, "/f", "2xx"); found {
			t.Fatalf("the download that sent no byte was observed under 2xx:\n%s", rig.registry.Text(RequestDurationMetric))
		}
	})
	for _, stream := range []struct{ name, header, value string }{
		{"an event stream", "Content-Type", "text/event-stream"},
		{"a download", "Content-Disposition", "attachment"},
	} {
		t.Run(stream.name+" whose first byte comes after the read deadline is a 5xx, as the 503 its client gets", func(t *testing.T) {
			rig := newObservedRig()
			ctx, end := context.WithCancelCause(context.Background())
			end(ErrReadDeadline)
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/late", nil).WithContext(ctx), "/late", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(stream.header, stream.value)
				w.WriteHeader(http.StatusOK)
				rig.clock.Advance(20 * time.Millisecond)
				_, _ = io.WriteString(w, "the first byte")
			})
			requireObserved(t, rig.registry, http.MethodGet, "/late", "5xx", 0.02)
		})
	}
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
	t.Run("a method no mount takes, PROPFIND, is other on the route that answered it", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest("PROPFIND", "/r", nil), "/r", func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(2 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		})
		requireObserved(t, rig.registry, OtherMethod, "/r", "2xx", 0.002)
		if text := string(rig.registry.Text(RequestDurationMetric)); strings.Contains(text, "PROPFIND") {
			t.Fatalf("the series names the method PROPFIND:\n%s", text)
		}
	})
	t.Run("an observer made before its methods are known times under the methods mounted later", func(t *testing.T) {
		registry := metrics.New()
		rig := observedRig{registry: registry, clock: clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)), observer: NewObserver(registry, nil)}
		get := func() {
			rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(w http.ResponseWriter, _ *http.Request) {
				rig.clock.Advance(2 * time.Millisecond)
				w.WriteHeader(http.StatusOK)
			})
		}
		get()
		requireObserved(t, registry, OtherMethod, "/r", "2xx", 0.002)
		if count, found := serverErrorCount(t, registry, http.MethodGet, "/r"); found {
			t.Fatalf("GET /r has the server error count %d before it is mounted, want no series", count)
		}
		rig.observer.Mount([]TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
		if count, found := serverErrorCount(t, registry, http.MethodGet, "/r"); !found || count != 0 {
			t.Fatalf("GET /r mounted after the start: server error series found %v with count %d, want it at 0\n%s", found, count, registry.Text(ServerErrorsMetric))
		}
		get()
		requireObserved(t, registry, http.MethodGet, "/r", "2xx", 0.002)
	})
	t.Run("a route that served nothing has no sample", func(t *testing.T) {
		rig := newObservedRig()
		HandlerOn("/idle", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), rig.clock, nil, nil)
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/served", nil), "/served", func(http.ResponseWriter, *http.Request) {})
		text := string(rig.registry.Text(RequestDurationMetric))
		if !strings.Contains(text, `route="/served"`) || strings.Contains(text, `route="/idle"`) {
			t.Fatalf("the series hold\n%s\nwant /served's alone", text)
		}
	})
	t.Run("a request no observer serves is timed by nothing", func(t *testing.T) {
		rig := newObservedRig()
		HandlerOn("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) }), rig.clock, nil, nil).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		if text := string(rig.registry.Text(RequestDurationMetric)); strings.Contains(text, "_count") {
			t.Fatalf("an unobserved request was observed:\n%s", text)
		}
	})
}

func TestADryRunIsObservedAndLoggedApartFromItsRoute(t *testing.T) {
	rig, logged := newObservedRig(), capture(t)
	const route = "/api/v2/issues/{key}/asks"
	serve := func(handler http.HandlerFunc) string {
		t.Helper()
		before := len(accesslogtest.Lines(logged.String()))
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v2/issues/ACME-1/asks", nil), route, handler)
		return strings.Join(accesslogtest.Lines(logged.String())[before:], "\n")
	}
	tried := serve(func(w http.ResponseWriter, r *http.Request) {
		NoteDryRun(r.Context())
		rig.clock.Advance(4 * time.Second)
		NoteComparison(r.Context(), []slog.Attr{slog.Int64("search_ms", 700)})
		w.WriteHeader(http.StatusOK)
	})
	requireObserved(t, rig.registry, http.MethodPost, route+"?dry_run=true", "2xx", 4)
	for _, field := range []string{`"route":"` + route + `"`, `"dry_run":true`, `"search_ms":700`, `"elapsed_ms":4000`} {
		if !strings.Contains(tried, field) {
			t.Errorf("the line of a dry run lacks %s: %s", field, tried)
		}
	}
	if _, found := requestSeries(t, rig.registry, http.MethodPost, route, "2xx"); found {
		t.Error("the dry run is observed under its route too")
	}
	created := serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	for _, field := range []string{"dry_run", "search_ms"} {
		if strings.Contains(created, field) {
			t.Errorf("the line of a create holds %s: %s", field, created)
		}
	}
	requireObserved(t, rig.registry, http.MethodPost, route, "2xx", 0)
}

// Once a method, route and status class has a series, observing another request in it allocates
// nothing, so timing a request adds no allocation to the request.
func TestAWarmObservationAllocatesNothing(t *testing.T) {
	observer := NewObserver(metrics.New(), []TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
	observer.observe(http.MethodGet, "/r", http.StatusOK, time.Millisecond)
	allocs := testing.AllocsPerRun(1000, func() { observer.observe(http.MethodGet, "/r", http.StatusOK, time.Millisecond) })
	if allocs != 0 {
		t.Fatalf("an observation in a series that exists allocates %v times, want 0", allocs)
	}
}

// Once a method, route and status class has a series, observing another request in it takes no
// lock of the observer's: it returns while another goroutine holds the observer's lock, as the
// first request of a new series does while it adds that series.
func TestAWarmObservationDoesNotWaitOnTheObserversLock(t *testing.T) {
	registry := metrics.New()
	observer := NewObserver(registry, []TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
	observer.observe(http.MethodGet, "/r", http.StatusOK, time.Millisecond)
	observer.mu.Lock()
	locked := true
	defer func() {
		if locked {
			observer.mu.Unlock()
		}
	}()
	testwait.Returns(t, "an observation in a series that exists, while the observer's lock is held", func() {
		observer.observe(http.MethodGet, "/r", http.StatusOK, time.Millisecond)
	})
	observer.mu.Unlock()
	locked = false
	if series, found := requestSeries(t, registry, http.MethodGet, "/r", "2xx"); !found || series.count != 2 {
		t.Fatalf("the series found %v with count %d, want both observations:\n%s", found, series.count, registry.Text(RequestDurationMetric))
	}
}

// The first observations of several series at once each make their own series, and every
// observation is counted: the goroutines race on the snapshot, and one that copies the snapshot
// while another stores its own must not drop either series. Some observe one key together, so
// the row also covers two first observations of one series.
func TestFirstObservationsAtOnceKeepEverySeriesAndItsCount(t *testing.T) {
	registry := metrics.New()
	observer := NewObserver(registry, []TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
	const routes, each = 8, 16
	start := make(chan struct{})
	var observing, done sync.WaitGroup
	for route := range routes {
		for range each {
			observing.Add(1)
			done.Add(1)
			go func() {
				defer done.Done()
				observing.Done()
				<-start
				observer.observe(http.MethodGet, "/r"+strconv.Itoa(route), http.StatusOK, time.Millisecond)
			}()
		}
	}
	observing.Wait()
	close(start)
	testwait.Returns(t, "every goroutine's first observation of its series", done.Wait)
	for route := range routes {
		name := "/r" + strconv.Itoa(route)
		series, found := requestSeries(t, registry, http.MethodGet, name, "2xx")
		if !found || series.count != each {
			t.Errorf("%s: series found %v with count %d, want %d\n%s", name, found, series.count, each, registry.Text(RequestDurationMetric))
		}
	}
}

// Mount is safe beside concurrent observations: every request is counted once, under OtherMethod
// or under its own method, and one observed after Mount returns is under its own method. A Mount that
// declares a server error series beside the answers that count in it loses none of them. Under
// -race, a Mount that mutates a published set is reported.
func TestMountWhileRequestsAreObservedCountsEveryRequest(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	observer := NewObserver(registry, nil)
	const workers, each = 8, 200
	start := make(chan struct{})
	var observing, done sync.WaitGroup
	for range workers {
		observing.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			observing.Done()
			<-start
			for range each {
				observer.observe(http.MethodGet, "/r", http.StatusOK, time.Millisecond)
				observer.observe(http.MethodGet, "/r", http.StatusInternalServerError, time.Millisecond)
			}
		}()
	}
	observing.Wait()
	close(start)
	for range each {
		observer.Mount([]TimedRoute{{Method: http.MethodGet, Pattern: "/r"}})
	}
	testwait.Returns(t, "every goroutine's observations", done.Wait)
	other, _ := requestSeries(t, registry, OtherMethod, "/r", "2xx")
	get, _ := requestSeries(t, registry, http.MethodGet, "/r", "2xx")
	if other.count+get.count != workers*each {
		t.Fatalf("%d requests under %s and %d under GET, want %d in all\n%s", other.count, OtherMethod, get.count, workers*each, registry.Text(RequestDurationMetric))
	}
	for _, method := range []string{OtherMethod, http.MethodGet} {
		failed, _ := requestSeries(t, registry, method, "/r", "5xx")
		if counted, _ := serverErrorCount(t, registry, method, "/r"); counted != failed.count {
			t.Errorf("%s /r counts %d server errors, and %d of its answers were 5xx", method, counted, failed.count)
		}
	}
	observer.observe(http.MethodGet, "/r", http.StatusOK, time.Millisecond)
	if after, _ := requestSeries(t, registry, http.MethodGet, "/r", "2xx"); after.count != get.count+1 {
		t.Fatalf("a request observed after Mount returned: GET count %d, want %d\n%s", after.count, get.count+1, registry.Text(RequestDurationMetric))
	}
}

// A handler can write any status net/http takes, 100 to 999, and each is labelled one of the five
// classes: a status of 600 and above, which no standard names, is 5xx, so no status a handler
// writes adds a code label of its own.
func TestEveryStatusAHandlerCanWriteIsOneOfTheFiveClasses(t *testing.T) {
	for status := 100; status <= 999; status++ {
		want := "5xx"
		if status < 600 {
			want = strconv.Itoa(status/100) + "xx"
		}
		if got := statusClass(status); got != want {
			t.Errorf("status %d is labelled %q, want %q", status, got, want)
		}
	}
}

func TestEachAnswerThatRefusesWorkIsCountedOnceByItsCode(t *testing.T) {
	t.Parallel()
	rig := newObservedRig()
	refuse := func(wait RefusedWait, codes ...string) {
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/edits", nil), "/edits", func(w http.ResponseWriter, r *http.Request) {
			for _, code := range codes {
				NoteOverloadRefusal(r.Context(), code, wait)
			}
			w.WriteHeader(http.StatusTooManyRequests)
		})
	}
	refuse(TurnWait)
	refuse(TurnWait, "EDIT_QUEUE_FULL")
	refuse(TurnWait, "EDIT_QUEUE_FULL", "EDIT_QUEUE_FULL")
	refuse(FirstWait, "DATABASE_BUSY")
	refuse(LaterWait, "DATABASE_BUSY")
	text := string(rig.registry.Text(OverloadRefusalsMetric))
	for refusal, want := range map[string]string{
		`EDIT_QUEUE_FULL",wait="turn`: "2",
		`DATABASE_BUSY",wait="first`:  "1",
		`DATABASE_BUSY",wait="later`:  "1",
	} {
		line := OverloadRefusalsMetric + `{method="POST",route="/edits",code="4xx",error="` + refusal + `"} ` + want + "\n"
		if !strings.Contains(text, line) {
			t.Errorf("the refusals read\n%s\nwant the line %s", text, line)
		}
	}
	if got := strings.Count(text, OverloadRefusalsMetric+"{"); got != 3 {
		t.Errorf("the refusals hold %d series, want one for each code and wait", got)
	}
}

func prioritiesSeries(t *testing.T, registry *metrics.Registry, api, form, code string) (accesslogtest.Series, bool) {
	t.Helper()
	return accesslogtest.HistogramSeries(t, string(registry.Text(PrioritiesRequestDurationMetric)),
		PrioritiesRequestDurationMetric, `{api="`+api+`",form="`+form+`",code="`+code+`"}`)
}

func requirePrioritiesObserved(t *testing.T, registry *metrics.Registry, api, form, code string, seconds float64) {
	t.Helper()
	series, found := prioritiesSeries(t, registry, api, form, code)
	if !found || series.Count != 1 || math.Abs(series.Sum-seconds) > 1e-9 {
		t.Fatalf("%s %s %s: series found %v with count %d and sum %g, want one observation of %g s\n%s",
			api, form, code, found, series.Count, series.Sum, seconds, registry.Text(PrioritiesRequestDurationMetric))
	}
}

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
	requirePrioritiesObserved(t, rig.registry, "v2", "summary", "5xx", 0.03)
}

func TestEachPrioritiesReadIsObservedOnceAtItsBoundary(t *testing.T) {
	read := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			NotePrioritiesForm(r.Context(), PrioritiesV1, PrioritiesFull)
			handler(w, r)
		}
	}
	t.Run("a reply is timed to the end of its last write, not to its handler's return", func(t *testing.T) {
		rig := newObservedRig()
		w := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock, per: 10 * time.Millisecond}
		rig.serve(w, httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(30 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			rig.clock.Advance(10 * time.Millisecond)
		}))
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "2xx", 0.04)
	})
	t.Run("a 304 with no body is timed to its header", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(20 * time.Millisecond)
			w.WriteHeader(http.StatusNotModified)
			rig.clock.Advance(10 * time.Millisecond)
		}))
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "3xx", 0.02)
	})
	t.Run("a handler that wrote nothing is timed to its return", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(http.ResponseWriter, *http.Request) {
			rig.clock.Advance(40 * time.Millisecond)
		}))
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "2xx", 0.04)
	})
	t.Run("a write before its handler noted its form is not timed, so the read is timed to its return", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", func(w http.ResponseWriter, r *http.Request) {
			rig.clock.Advance(10 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			NotePrioritiesForm(r.Context(), PrioritiesV1, PrioritiesFull)
			rig.clock.Advance(30 * time.Millisecond)
		})
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "2xx", 0.04)
	})
	t.Run("a 404 is a 4xx", func(t *testing.T) {
		rig := newObservedRig()
		rig.serve(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil), "/r", read(func(w http.ResponseWriter, _ *http.Request) {
			rig.clock.Advance(5 * time.Millisecond)
			http.Error(w, "no", http.StatusNotFound)
		}))
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "4xx", 0.005)
	})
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
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "5xx", 0)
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
		requirePrioritiesObserved(t, rig.registry, "v1", "full", "4xx", 0.075)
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
			requirePrioritiesObserved(t, rig.registry, noted.apiLabel, noted.formLabel, "2xx", float64(i+1)/1000)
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
}
