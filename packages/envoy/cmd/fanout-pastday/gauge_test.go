package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// monitoringRig is a fake Cloud Monitoring, which answers each request with answer, and a gcloud
// that prints its access token.
type monitoringRig struct {
	mu       sync.Mutex
	requests []url.Values
	server   *httptest.Server
	reader   monitoring
}

func newMonitoringRig(t *testing.T, answer func(query url.Values) string) *monitoringRig {
	t.Helper()
	dir := t.TempDir()
	gcloud := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(gcloud, []byte("#!/bin/sh\n[ \"$*\" = \"auth print-access-token\" ] || exit 3\necho example-token\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	rig := &monitoringRig{}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.mu.Lock()
		rig.requests = append(rig.requests, r.URL.Query())
		rig.mu.Unlock()
		if r.URL.Path != "/v3/projects/example-project/timeSeries" || r.Header.Get("Authorization") != "Bearer example-token" {
			http.Error(w, "wrong path or token", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, answer(r.URL.Query()))
	}))
	t.Cleanup(rig.server.Close)
	rig.reader = monitoring{gcloud: gcloud, root: rig.server.URL, client: rig.server.Client(), project: "example-project"}
	return rig
}

func (r *monitoringRig) asked() []url.Values {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]url.Values(nil), r.requests...)
}

// The gauge read asks Cloud Monitoring for the raw points of each gauge in the listener
// namespaces, with gcloud's access token, follows each page, keeps of each point its gauge, time,
// value, namespace and pod (the pod label, or the instance without its port), writes one file a
// gauge and day, and reads no file that is written.
func TestTheGaugeReadKeepsEachPodsRawPoints(t *testing.T) {
	rig := newMonitoringRig(t, func(query url.Values) string {
		if query.Get("interval.startTime") != "2026-12-01T00:00:00Z" || !strings.Contains(query.Get("filter"), "envoy_active_sessions") {
			return `{}`
		}
		if query.Get("pageToken") == "" {
			return `{"timeSeries":[{"metric":{"type":"x","labels":{"pod":"listener-a-1"}},"resource":{"type":"prometheus_target","labels":{"namespace":"ns-a","job":"listener","instance":"10.0.0.1:9090","project_id":"example-project"}},
				"points":[{"interval":{"startTime":"2026-12-01T00:01:00Z","endTime":"2026-12-01T00:01:00Z"},"value":{"doubleValue":12}},{"interval":{"endTime":"2026-12-01T00:00:00Z"},"value":{"doubleValue":11}}]}],
				"nextPageToken":"page-2"}`
		}
		return `{"timeSeries":[{"metric":{"labels":{}},"resource":{"labels":{"namespace":"ns-b","job":"other","instance":"listener-b-2:metrics"}},
			"points":[{"interval":{"endTime":"2026-12-01T00:00:30Z"},"value":{"int64Value":"9"}}]}]}`
	})
	cfg := gaugeCopy{
		monitoring: rig.reader, out: filepath.Join(t.TempDir(), "gauge"),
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
	asked := rig.asked()
	if len(asked) != 5 {
		t.Errorf("the read made %d requests, want two pages of the first day of the first gauge and one for each other day and gauge", len(asked))
	}
	if got, want := asked[0].Get("filter"), `metric.type="prometheus.googleapis.com/envoy_active_sessions/gauge" AND resource.labels.namespace=one_of("ns-a","ns-b")`; got != want {
		t.Errorf("filter %q, want %q", got, want)
	}
	if asked[0].Get("interval.endTime") != "2026-12-02T00:00:00Z" || asked[0].Has("aggregation.perSeriesAligner") {
		t.Errorf("the first request asked %v, want the raw points of the first day", asked[0])
	}
	if err := copyGauge(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the second read: %v", err)
	}
	if again := rig.asked(); len(again) != len(asked) {
		t.Errorf("the second read asked again for files already written")
	}
}

// The entries read asks Cloud Monitoring for Cloud Logging's count of the entries the listener
// containers wrote, summed a minute and over each pod's series, and keeps each pod's lines in the
// minute that ends at the point's end time.
func TestTheEntriesReadKeepsEachPodsLinesAMinute(t *testing.T) {
	rig := newMonitoringRig(t, func(url.Values) string {
		return `{"timeSeries":[{"metric":{"type":"logging.googleapis.com/log_entry_count"},"resource":{"type":"k8s_container","labels":{"pod_name":"listener-a-7d9-x1","namespace_name":"ns-a","container_name":"listener-a"}},
			"points":[{"interval":{"startTime":"2026-12-01T00:01:00Z","endTime":"2026-12-01T00:02:00Z"},"value":{"int64Value":"611"}},{"interval":{"startTime":"2026-12-01T00:00:00Z","endTime":"2026-12-01T00:01:00Z"},"value":{"int64Value":"0"}}]}]}`
	})
	cfg := entryCopy{
		monitoring: rig.reader, out: filepath.Join(t.TempDir(), "gauge"), namespaces: []string{"ns-a", "ns-b"}, containers: []string{"listener-a", "listener"},
		from: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	}
	if err := copyEntries(testwait.Context(t), cfg, io.Discard); err != nil {
		t.Fatalf("the read: %v", err)
	}
	want := `{"minute":"2026-12-01T00:01:00Z","namespace":"ns-a","container":"listener-a","pod":"listener-a-7d9-x1","lines":611}
{"minute":"2026-12-01T00:00:00Z","namespace":"ns-a","container":"listener-a","pod":"listener-a-7d9-x1","lines":0}
`
	if got := readFileRows(t, filepath.Join(cfg.out, "entries-2026-12-01T00-00-00Z.jsonl")); got != want {
		t.Errorf("the day holds\n%s\nwant\n%s", got, want)
	}
	asked := rig.asked()
	if len(asked) != 1 {
		t.Fatalf("the read made %d requests, want 1", len(asked))
	}
	for key, want := range map[string][]string{
		"filter":                         {`metric.type="logging.googleapis.com/log_entry_count" AND resource.type="k8s_container" AND resource.labels.namespace_name=one_of("ns-a","ns-b") AND resource.labels.container_name=one_of("listener-a","listener")`},
		"aggregation.alignmentPeriod":    {"60s"},
		"aggregation.perSeriesAligner":   {"ALIGN_SUM"},
		"aggregation.crossSeriesReducer": {"REDUCE_SUM"},
		"aggregation.groupByFields":      {"resource.labels.pod_name", "resource.labels.namespace_name", "resource.labels.container_name"},
		"interval.startTime":             {"2026-12-01T00:00:00Z"},
		"interval.endTime":               {"2026-12-02T00:00:00Z"},
	} {
		if got := asked[0][key]; strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}
