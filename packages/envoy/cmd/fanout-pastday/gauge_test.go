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

// The gauge read asks Cloud Monitoring for the raw points of the gauge in the listener
// namespaces, with gcloud's access token, follows each page, keeps of each point its time, value
// and series labels, writes one file a day, and reads no day whose file is written.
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
		if r.URL.Query().Get("interval.startTime") != "2026-12-01T00:00:00Z" {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"timeSeries":[{"metric":{"type":"x","labels":{"pod":"listener-a-1"}},"resource":{"type":"prometheus_target","labels":{"namespace":"ns-a","job":"listener","instance":"10.0.0.1:9090","project_id":"example-project"}},
				"points":[{"interval":{"startTime":"2026-12-01T00:01:00Z","endTime":"2026-12-01T00:01:00Z"},"value":{"doubleValue":12}},{"interval":{"endTime":"2026-12-01T00:00:00Z"},"value":{"doubleValue":11}}]}],
				"nextPageToken":"page-2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"timeSeries":[{"metric":{"labels":{}},"resource":{"labels":{"namespace":"ns-b","job":"other","instance":"10.0.0.2:9090"}},
			"points":[{"interval":{"endTime":"2026-12-01T00:00:30Z"},"value":{"int64Value":"9"}}]}]}`)
	}))
	defer server.Close()
	cfg := gaugeCopy{
		gcloud: gcloud, monitoring: server.URL, client: server.Client(), project: "example-project", out: filepath.Join(dir, "gauge"),
		metric: "prometheus.googleapis.com/envoy_active_sessions/gauge", namespaces: []string{"ns-a", "ns-b"},
		from: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
	}
	if err := copyGauge(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}
	want := `{"time":"2026-12-01T00:01:00Z","value":12,"namespace":"ns-a","job":"listener","instance":"10.0.0.1:9090","pod":"listener-a-1"}
{"time":"2026-12-01T00:00:00Z","value":11,"namespace":"ns-a","job":"listener","instance":"10.0.0.1:9090","pod":"listener-a-1"}
{"time":"2026-12-01T00:00:30Z","value":9,"namespace":"ns-b","job":"other","instance":"10.0.0.2:9090","pod":""}
`
	if got := readFileRows(t, filepath.Join(cfg.out, "gauge-2026-12-01T00-00-00Z.jsonl")); got != want {
		t.Errorf("the first day holds\n%s\nwant\n%s", got, want)
	}
	if got := readFileRows(t, filepath.Join(cfg.out, "gauge-2026-12-02T00-00-00Z.jsonl")); got != "" {
		t.Errorf("the second day holds %q, want nothing", got)
	}
	mu.Lock()
	first := requests[0].URL.Query()
	asked := len(requests)
	mu.Unlock()
	if asked != 3 {
		t.Errorf("the read made %d requests, want two pages of the first day and one of the second", asked)
	}
	if got, want := first.Get("filter"), `metric.type="prometheus.googleapis.com/envoy_active_sessions/gauge" AND resource.labels.namespace=one_of("ns-a","ns-b")`; got != want {
		t.Errorf("filter %q, want %q", got, want)
	}
	if first.Get("interval.endTime") != "2026-12-02T00:00:00Z" || first.Has("aggregation.perSeriesAligner") {
		t.Errorf("the first request asked %v, want the raw points of the first day", first)
	}
	if strings.Contains(readFileRows(t, filepath.Join(cfg.out, "gauge-2026-12-01T00-00-00Z.jsonl")), "example-project") {
		t.Error("the gauge file holds the project's name")
	}
	if err := copyGauge(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the second read: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != asked {
		t.Errorf("the second read asked again for days already written")
	}
}
