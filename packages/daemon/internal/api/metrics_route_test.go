package api

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func TestMetricsRouteServesTheCatalogue(t *testing.T) {
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: RoutePatterns(), Roles: []string{"implementer"}, Phases: []string{"planning"}, OutboxKinds: []string{"supervise"}, FrameClasses: []string{"hello"}, ClaimStates: []string{"running"}, Apps: []string{"implement"}})
	server := NewServer("127.0.0.1", 8437, Options{Metrics: r})
	response := httptest.NewRecorder()
	server.Handler.ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", response.Code)
	}
	if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("content type = %q", response.Header().Get("Content-Type"))
	}
	if response.Header().Get("Legion-Daemon-Contract") == "" {
		t.Fatal("missing contract header")
	}
	f, err := os.Open("../metrics/testdata/catalogue.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close catalogue: %v", err)
		}
	}()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 2 {
			t.Fatalf("bad catalogue line %q", scan.Text())
		}
		if fields[1] == "eager" && !strings.Contains(response.Body.String(), "# TYPE "+fields[0]+" ") {
			t.Errorf("missing %s", fields[0])
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyStatePagesEnterTheStatePageSeries(t *testing.T) {
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: RoutePatterns()})
	srv := NewServer("127.0.0.1", 8437, Options{Metrics: r, State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}}})
	for _, target := range []string{"/legion/v1/state", "/legion/v1/state?view=observed"} {
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", target, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_state_page_seconds_count{project="TEST"} 0`,
		`legion_http_request_seconds_count{project="TEST",route="GET /legion/v1/state"} 2`,
		`legion_http_requests_total{code="2xx",project="TEST",route="GET /legion/v1/state"} 2`,
		`legion_http_response_bytes_count{project="TEST",route="GET /legion/v1/state"} 2`,
	} {
		if !strings.Contains(w.Body.String(), "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}

	s := &server{metrics: r}
	h := s.measured("GET /legion/v1/state", func(w http.ResponseWriter, req *http.Request) {
		markStatePage(req)
		w.WriteHeader(http.StatusNoContent)
	})
	h(httptest.NewRecorder(), httptest.NewRequest("GET", "/legion/v1/state", nil))
	w = httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "\n"+`legion_state_page_seconds_count{project="TEST"} 1`+"\n") {
		t.Error("marked page was not counted")
	}
	if !strings.Contains(w.Body.String(), "\n"+`legion_http_request_seconds_count{project="TEST",route="GET /legion/v1/state"} 2`+"\n") {
		t.Error("page entered the HTTP series")
	}
	if !strings.Contains(w.Body.String(), "\n"+`legion_http_requests_total{code="2xx",project="TEST",route="GET /legion/v1/state"} 2`+"\n") {
		t.Error("page entered the HTTP request counter")
	}
	if !strings.Contains(w.Body.String(), "\n"+`legion_http_response_bytes_count{project="TEST",route="GET /legion/v1/state"} 2`+"\n") {
		t.Error("page entered the HTTP response-byte series")
	}
}

func TestMeasuredResponseStatusBytesAndRoutePattern(t *testing.T) {
	cases := []struct {
		name, pattern, target, class string
		status, bytes                int
		chunks                       []string
	}{
		{"implicit", "GET /healthz", "/healthz", "2xx", 0, 2, []string{"hi"}},
		{"error", "GET /legion/v1/issues/{key}/record", "/legion/v1/issues/LEGION-1/record", "4xx", http.StatusTeapot, 6, []string{"hello", "!"}},
		{"redirect", "GET /healthz", "/healthz", "3xx", http.StatusFound, 0, nil},
		{"server-error", "GET /healthz", "/healthz", "5xx", http.StatusInternalServerError, 0, nil},
		{"empty", "GET /healthz", "/healthz", "2xx", http.StatusNoContent, 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: RoutePatterns()})
			s := &server{metrics: r}
			handler := s.measured(tc.pattern, func(w http.ResponseWriter, _ *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				for _, chunk := range tc.chunks {
					if _, err := w.Write([]byte(chunk)); err != nil {
						t.Errorf("write response: %v", err)
					}
				}
			})
			handler(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.target, nil))
			scrape := httptest.NewRecorder()
			r.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			for _, want := range []string{
				fmt.Sprintf(`legion_http_request_seconds_count{project="TEST",route="%s"} 1`, tc.pattern),
				fmt.Sprintf(`legion_http_requests_total{code="%s",project="TEST",route="%s"} 1`, tc.class, tc.pattern),
				fmt.Sprintf(`legion_http_response_bytes_count{project="TEST",route="%s"} 1`, tc.pattern),
				fmt.Sprintf(`legion_http_response_bytes_sum{project="TEST",route="%s"} %d`, tc.pattern, tc.bytes),
			} {
				if !strings.Contains(scrape.Body.String(), "\n"+want+"\n") {
					t.Errorf("missing exact sample %q", want)
				}
			}
			if strings.Contains(scrape.Body.String(), "LEGION-1") {
				t.Error("the concrete issue key appeared in a metric")
			}
		})
	}
}

func TestParameterizedRouteUsesItsPattern(t *testing.T) {
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: RoutePatterns()})
	s := NewServer("127.0.0.1", 8437, Options{Metrics: r, State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}}})
	response := httptest.NewRecorder()
	s.Handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/legion/v1/issues/LEGION-1/record", nil))
	if response.Code < 300 {
		t.Fatalf("expected a non-success response, got %d", response.Code)
	}
	scrape := httptest.NewRecorder()
	r.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	want := `legion_http_requests_total{code="4xx",project="TEST",route="GET /legion/v1/issues/{key}/record"} 1`
	if !strings.Contains(scrape.Body.String(), "\n"+want+"\n") {
		t.Errorf("missing exact sample %q", want)
	}
	if strings.Contains(scrape.Body.String(), "LEGION-1") {
		t.Error("the concrete issue key appeared in a metric")
	}
}

func TestHTTPDurationCombinesStatusClasses(t *testing.T) {
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Routes: RoutePatterns()})
	s := &server{metrics: r}
	for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusBadRequest, http.StatusInternalServerError} {
		s.measured("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		})(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	}
	scrape := httptest.NewRecorder()
	r.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()
	for _, sample := range []string{
		`legion_http_request_seconds_count{project="TEST",route="GET /healthz"} 4`,
		`legion_http_requests_total{code="2xx",project="TEST",route="GET /healthz"} 1`,
		`legion_http_requests_total{code="3xx",project="TEST",route="GET /healthz"} 1`,
		`legion_http_requests_total{code="4xx",project="TEST",route="GET /healthz"} 1`,
		`legion_http_requests_total{code="5xx",project="TEST",route="GET /healthz"} 1`,
	} {
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing exact sample %q", sample)
		}
	}
	if strings.Contains(body, `legion_http_request_seconds_count{code=`) {
		t.Error("duration histogram still carries the status code")
	}
}
