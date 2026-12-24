package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The gauge read asks Cloud Monitoring for the raw points of each gauge in the listener
// namespaces, with gcloud's access token, follows each page, keeps of each point its gauge, time,
// value, namespace and pod (the pod label, or the instance without its port), writes one file a
// gauge and day, and reads no file that is written.
func TestTheGaugeReadKeepsEachPodsRawPoints(t *testing.T) {
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\n[ \"$*\" = \"auth print-access-token\" ] || exit 3\necho example-token\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var requests []*http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r)
		mu.Unlock()
		if r.URL.Path != "/v3/projects/example-project/timeSeries" || r.Header.Get("Authorization") != "Bearer example-token" {
			http.Error(w, "wrong path or token", http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("interval.startTime") != "2026-12-01T00:00:00Z" || !strings.Contains(r.URL.Query().Get("filter"), "envoy_active_sessions") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"timeSeries":[{"metric":{"type":"x","labels":{"pod":"listener-a-1"}},"resource":{"type":"prometheus_target","labels":{"namespace":"ns-a","job":"listener","instance":"10.0.0.1:9090","project_id":"example-project"}},
				"points":[{"interval":{"startTime":"2026-12-01T00:01:00Z","endTime":"2026-12-01T00:01:00Z"},"value":{"doubleValue":12}},{"interval":{"endTime":"2026-12-01T00:00:00Z"},"value":{"doubleValue":11}}]}],
				"nextPageToken":"page-2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"timeSeries":[{"metric":{"labels":{}},"resource":{"labels":{"namespace":"ns-b","job":"other","instance":"listener-b-2:metrics"}},
			"points":[{"interval":{"endTime":"2026-12-01T00:00:30Z"},"value":{"int64Value":"9"}}]}]}`)
	}))
	defer server.Close()
	cfg := gaugeCopy{
		gcloud: gcloud, monitoring: server.URL, client: server.Client(), project: "example-project", out: filepath.Join(dir, "gauge"),
		gauges: []string{"envoy_active_sessions", "envoy_active_interests"}, namespaces: []string{"ns-a", "ns-b"},
		from: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
	}
	if err := copyGauge(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}
	want := `{"gauge":"envoy_active_sessions","time":"2026-12-01T00:01:00Z","value":12,"namespace":"ns-a","pod":"listener-a-1"}
{"gauge":"envoy_active_sessions","time":"2026-12-01T00:00:00Z","value":11,"namespace":"ns-a","pod":"listener-a-1"}
{"gauge":"envoy_active_sessions","time":"2026-12-01T00:00:30Z","value":9,"namespace":"ns-b","pod":"listener-b-2"}
`
	if got := readFileRows(t, filepath.Join(cfg.out, "gauge-envoy_active_sessions-2026-12-01T00-00-00Z.jsonl")); got != want {
		t.Errorf("the first day holds\n%s\nwant\n%s", got, want)
	}
	for _, empty := range []string{"gauge-envoy_active_sessions-2026-12-02T00-00-00Z.jsonl", "gauge-envoy_active_interests-2026-12-01T00-00-00Z.jsonl"} {
		if got := readFileRows(t, filepath.Join(cfg.out, empty)); got != "" {
			t.Errorf("%s holds %q, want nothing", empty, got)
		}
	}
	mu.Lock()
	first := requests[0].URL.Query()
	asked := len(requests)
	mu.Unlock()
	if asked != 5 {
		t.Errorf("the read made %d requests, want two pages of the first day of the first gauge and one for each other day and gauge", asked)
	}
	if got, want := first.Get("filter"), `metric.type="prometheus.googleapis.com/envoy_active_sessions/gauge" AND resource.labels.namespace=one_of("ns-a","ns-b")`; got != want {
		t.Errorf("filter %q, want %q", got, want)
	}
	if first.Get("interval.endTime") != "2026-12-02T00:00:00Z" || first.Has("aggregation.perSeriesAligner") {
		t.Errorf("the first request asked %v, want the raw points of the first day", first)
	}
	if err := copyGauge(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the second read: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != asked {
		t.Errorf("the second read asked again for files already written")
	}
}
