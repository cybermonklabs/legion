package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/metricstest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

const requestDurationFamily = "broker_http_request_duration_seconds"

// requestDurationCount reads all histogram counts, not just a wanted label set, so a request
// recorded twice under different labels fails as well as one recorded twice under the same labels.
func requestDurationCount(t *testing.T, text string) float64 {
	t.Helper()
	var total float64
	for _, sample := range metricstest.Samples(t, text) {
		if string(sample.Metric["__name__"]) == requestDurationFamily+"_count" {
			total += float64(sample.Value)
		}
	}
	return total
}

func TestEachAnsweredRequestIsTimedByRoute(t *testing.T) {
	t.Parallel()
	var deps api.Deps
	ts := newTestServerWith(t, func(d *api.Deps) { deps = *d })
	wildcard := regexp.MustCompile(`\{[^}]+\}`)
	check := func(t *testing.T, handler http.Handler, registry *prometheus.Registry, method, path, pattern, class string, status int, panics bool) {
		t.Helper()
		before := metricstest.Text(t, registry)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, ts.URL+path, nil)
		func() {
			defer func() {
				got := recover()
				if panics && got != http.ErrAbortHandler || !panics && got != nil {
					t.Fatalf("%s %s panic = %v, want panic=%t", method, path, got, panics)
				}
			}()
			handler.ServeHTTP(w, req)
		}()
		if panics {
			status = http.StatusInternalServerError
		} else if status == 0 {
			status = w.Code
		} else if w.Code != status {
			t.Fatalf("%s %s = %d %s, want %d", method, path, w.Code, w.Body, status)
		}
		after := metricstest.Text(t, registry)
		labelMethod := method
		if method == "BREW" {
			labelMethod = "other"
		}
		labels := fmt.Sprintf("route=%q,method=%q,code=%q,caller_class=%q", pattern, labelMethod, strconv.Itoa(status/100)+"xx", class)
		got := metricstest.ValueOf(t, after, requestDurationFamily+"_count", labels) - metricstest.ValueOf(t, before, requestDurationFamily+"_count", labels)
		if got != 1 {
			t.Errorf("%s %s histogram count delta = %v for {%s}, want 1", method, path, got, labels)
		}
		if got := requestDurationCount(t, after) - requestDurationCount(t, before); got != 1 {
			t.Errorf("%s %s added %v histogram samples across all labels, want exactly 1", method, path, got)
		}
	}

	rows := api.RequestMetricRoutes()
	if len(rows) == 0 {
		t.Fatal("the API route inventory is empty")
	}
	for _, row := range rows {
		t.Run("API "+row[0]+" "+row[1], func(t *testing.T) {
			path := wildcard.ReplaceAllString(row[1], "00000000-0000-0000-0000-000000000001")
			if strings.Contains(row[1], "{name}") {
				path = strings.Replace(row[1], "{name}", "bad%20name", 1)
			}
			check(t, ts.handler, ts.registry, row[0], path, row[0]+" "+row[1], row[2], 0, false)
		})
	}
	t.Run("unmatched 404", func(t *testing.T) {
		check(t, ts.handler, ts.registry, http.MethodGet, "/not-a-broker-route", "unmatched", answer.CallerPublic, http.StatusNotFound, false)
	})
	t.Run("nonstandard method", func(t *testing.T) {
		check(t, ts.handler, ts.registry, "BREW", "/healthz", "unmatched", answer.CallerPublic, http.StatusMethodNotAllowed, false)
	})
	t.Run("authenticated caller", func(t *testing.T) {
		before := metricstest.Text(t, ts.registry)
		status, _ := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
		if status != http.StatusOK {
			t.Fatalf("authenticated pending read = %d, want 200", status)
		}
		after := metricstest.Text(t, ts.registry)
		labels := `route="GET /v1/pending",method="GET",code="2xx",caller_class="account"`
		if got := metricstest.ValueOf(t, after, requestDurationFamily+"_count", labels) - metricstest.ValueOf(t, before, requestDurationFamily+"_count", labels); got != 1 {
			t.Errorf("authenticated request histogram delta = %v, want 1 for {%s}", got, labels)
		}
		if got := requestDurationCount(t, after) - requestDurationCount(t, before); got != 1 {
			t.Errorf("authenticated request added %v histogram samples, want exactly 1", got)
		}
	})

	// Use the existing rig's real dependencies for RegisterEdge too. These audience fields are
	// fixed before this edge serves anything, just as main wires them before opening listeners.
	const edgeURL = "https://secrets.edge.example"
	deps.MachineLogin.EdgeAudience = edgeURL
	deps.Machine.EdgeAudience = edgeURL
	deps.Enroll.Chain.EdgeAudience = edgeURL
	edgeMux := http.NewServeMux()
	api.RegisterEdge(edgeMux, deps, api.Edge{URL: edgeURL, VerificationURL: "https://dispatch.edge.example/credentials/machine"})
	edgeRegistry := prometheus.NewRegistry()
	edge := answer.EdgeMiddleware(edgeMux, answer.NewAnswers(edgeRegistry))
	edgeRows := api.EdgeMetricRoutes()
	if len(edgeRows) == 0 {
		t.Fatal("the edge route inventory is empty")
	}
	for _, row := range edgeRows {
		t.Run("edge "+row[0]+" "+row[1], func(t *testing.T) {
			// The login routes' real gates quietly refuse the absent forwarding header.
			check(t, edge, edgeRegistry, row[0], row[1], row[0]+" "+row[1], answer.CallerPublic, 0, false)
		})
	}
	t.Run("edge unmatched 404", func(t *testing.T) {
		check(t, edge, edgeRegistry, http.MethodGet, "/not-an-edge-route", "unmatched", answer.CallerPublic, http.StatusNotFound, false)
	})

	// These handlers cover completion states no real route deliberately produces: an empty
	// answer, a quiet refusal and a panic after a different status has already been written.
	for _, port := range []string{"API", "edge"} {
		registry := prometheus.NewRegistry()
		metrics := answer.NewAnswers(registry)
		mux := http.NewServeMux()
		mux.HandleFunc("GET /empty", func(http.ResponseWriter, *http.Request) {})
		mux.HandleFunc("GET /quiet", func(w http.ResponseWriter, r *http.Request) {
			answer.FromContext(r.Context()).NoteQuiet()
			w.WriteHeader(http.StatusTooManyRequests)
		})
		mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) {
			answer.FromContext(r.Context()).NoteCaller(answer.CallerSession, "not-a-label")
			w.WriteHeader(http.StatusAccepted)
			panic(http.ErrAbortHandler)
		})
		handler := answer.Middleware(mux, metrics)
		if port == "edge" {
			handler = answer.EdgeMiddleware(mux, metrics)
		}
		for _, row := range []struct {
			path, class string
			status      int
			panics      bool
		}{
			{"/empty", answer.CallerPublic, http.StatusOK, false},
			{"/quiet", answer.CallerPublic, http.StatusTooManyRequests, false},
			{"/panic", answer.CallerSession, http.StatusInternalServerError, true},
		} {
			t.Run(port+" "+row.path, func(t *testing.T) {
				check(t, handler, registry, http.MethodGet, row.path, "GET "+row.path, row.class, row.status, row.panics)
			})
		}
	}
}

func TestTheDurationBucketsHoldEachTenfoldBound(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	fake := clocktest.New(time.Unix(1_700_000_000, 0))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /timed", func(w http.ResponseWriter, r *http.Request) {
		answer.FromContext(r.Context()).NoteCaller(answer.CallerSession, "not-a-label")
		fake.Advance(250 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	})
	answer.MiddlewareOn(mux, answer.NewAnswers(registry), fake).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/timed", nil))
	text := metricstest.Text(t, registry)
	labels := `route="GET /timed",method="GET",code="2xx",caller_class="session"`
	if got := metricstest.ValueOf(t, text, requestDurationFamily+"_sum", labels); got != 0.25 {
		t.Errorf("duration sum = %v, want 0.25 seconds on the recorder's clock", got)
	}
	var bounds []float64
	for _, sample := range metricstest.Samples(t, text) {
		if string(sample.Metric["__name__"]) != requestDurationFamily+"_bucket" {
			continue
		}
		bound, err := strconv.ParseFloat(string(sample.Metric["le"]), 64)
		if err != nil {
			t.Fatal(err)
		}
		if string(sample.Metric["le"]) == "+Inf" {
			if sample.Value != 1 {
				t.Errorf("+Inf bucket count = %v, want 1", sample.Value)
			}
			continue
		}
		bounds = append(bounds, bound)
		want := 0.0
		if bound >= 0.25 {
			want = 1
		}
		if float64(sample.Value) != want {
			t.Errorf("bucket %v count = %v, want %v", bound, sample.Value, want)
		}
	}
	slices.Sort(bounds)
	want := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.15, 0.2, 0.3, 0.5, 1, 2, 5, 10, 30}
	if !slices.Equal(bounds, want) {
		t.Errorf("duration bucket boundaries = %v, want exactly %v", bounds, want)
	}
}
