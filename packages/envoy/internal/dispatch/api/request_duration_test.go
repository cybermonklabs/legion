package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// slowWrite is how long each write of the slow writer takes on the server's clock: a reply timed
// to the end of its last write is observed at least this long after its route took it.
const slowWrite = time.Second

// slowWriter is a response writer whose every Write and Flush takes slowWrite on clock, as a
// slow client's does, the time passing before the bytes go.
type slowWriter struct {
	*httptest.ResponseRecorder
	clock *clocktest.Fake
}

func (w *slowWriter) Write(body []byte) (int, error) {
	w.clock.Advance(slowWrite)
	return w.ResponseRecorder.Write(body)
}

func (w *slowWriter) Flush() {
	w.clock.Advance(slowWrite)
	w.ResponseRecorder.Flush()
}

// durationRig is a test server on a held clock (the wall clock plus what the slow writer adds)
// under the priorities series, as cmd/dispatch mounts it (accesslog.Served).
type durationRig struct {
	observed http.Handler
	registry *metrics.Registry
	clock    *clocktest.Fake
}

func newDurationRig(t *testing.T) durationRig {
	t.Helper()
	clock := clocktest.Held()
	registry := metrics.New()
	handler, _, _ := newTestServer(t, testServerOptions{clock: clock})
	observed := accesslog.Served(accesslog.NewObserver(registry), "", handler)
	return durationRig{observed: observed, registry: registry, clock: clock}
}

// durationSample reads one histogram's count and sum from the registry's text. An unobserved
// label set has no lines and reads as zero for both.
func durationSample(t *testing.T, text, name, labels string) (int64, float64) {
	t.Helper()
	var count int64
	var sum float64
	for line := range strings.SplitSeq(text, "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		var err error
		switch line[:cut] {
		case name + "_count" + labels:
			count, err = strconv.ParseInt(line[cut+1:], 10, 64)
		case name + "_sum" + labels:
			sum, err = strconv.ParseFloat(line[cut+1:], 64)
		}
		if err != nil {
			t.Fatalf("invalid histogram sample %q: %v", line, err)
		}
	}
	return count, sum
}

// TestThePrioritiesRoutesRecordEachForm holds that each priorities read adds one observation to
// its own form's series alone, timed to the end of its reply's last write, and that another route
// adds none.
//
// Negative control: listPrioritiesV2 noting accesslog.PrioritiesFull for every read fails the
// v2/summary row, which then adds its observation under v2/full.
func TestThePrioritiesRoutesRecordEachForm(t *testing.T) {
	t.Parallel()
	rig := newDurationRig(t)
	const metric = accesslog.PrioritiesRequestDurationMetric
	for i, request := range prioritytest.RouteForms {
		t.Run(request.API+"/"+request.Form, func(t *testing.T) {
			before := string(rig.registry.Text(metric))
			response := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock}
			rig.observed.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, request.Target, nil, "alice"))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %.200s, want 200", request.Target, response.Code, response.Body.String())
			}
			after := string(rig.registry.Text(metric))
			for j, series := range prioritytest.RouteForms {
				labels := `{api="` + series.API + `",form="` + series.Form + `",code="2xx"}`
				beforeCount, beforeSum := durationSample(t, before, metric, labels)
				afterCount, afterSum := durationSample(t, after, metric, labels)
				switch count, took := afterCount-beforeCount, afterSum-beforeSum; {
				case i != j && count != 0:
					t.Errorf("%s: GET %s added %d observations, want none", labels, request.Target, count)
				case i == j && count != 1:
					t.Errorf("%s: GET %s added %d observations, want 1", labels, request.Target, count)
				case i == j && took < slowWrite.Seconds():
					t.Errorf("%s: GET %s was observed at %g s, before its write of %s ended", labels, request.Target, took, slowWrite)
				}
			}
		})
	}
	t.Run("another route", func(t *testing.T) {
		before := string(rig.registry.Text(metric))
		const route = "/api/v1/whoami"
		response := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock}
		rig.observed.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, route, nil, "alice"))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %.200s, want 200", route, response.Code, response.Body.String())
		}
		if after := string(rig.registry.Text(metric)); after != before {
			t.Fatalf("GET %s changed the priorities series:\nbefore:\n%s\nafter:\n%s", route, before, after)
		}
	})
}
