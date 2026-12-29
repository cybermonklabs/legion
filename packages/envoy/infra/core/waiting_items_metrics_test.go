package core_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

var updateWaitingMetrics = flag.Bool("update-waiting-items-metrics", false, "rewrite the collector's served series and alert inputs")

func metricsAt(t *testing.T, endpoint string) string {
	t.Helper()
	handler, err := core.WaitingItemsMetrics(endpoint, &http.Client{Timeout: time.Second})
	require.NoError(t, err)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, response.Code)
	return response.Body.String()
}

func metricValues(t *testing.T, text string) map[string]float64 {
	t.Helper()
	values := map[string]float64{}
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		require.Len(t, fields, 2)
		value, err := strconv.ParseFloat(fields[1], 64)
		require.NoError(t, err)
		values[fields[0]] = value
	}
	return values
}

func TestWaitingItemsMetricsReadOnlyMetadataOnARealHub(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	var config natsgo.StreamConfig
	for _, store := range topology.Declared() {
		if store.Name() == "KV_envoy_waiting_items" {
			config = store.Config()
		}
	}
	config.Replicas, config.Storage, config.MaxBytes = 1, natsgo.MemoryStorage, 1<<20
	_, err = js.AddStream(&config)
	require.NoError(t, err)
	ack, err := js.Publish("$KV.envoy_waiting_items.opaque", []byte("PRIVATE_ITEM_TEXT"))
	require.NoError(t, err)
	before, err := js.StreamInfo(config.Name)
	require.NoError(t, err)
	var readPath string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readPath = r.URL.RequestURI()
		require.Equal(t, "/jsz", r.URL.Path)
		require.Equal(t, "true", r.URL.Query().Get("streams"))
		require.Equal(t, "true", r.URL.Query().Get("stream-leader-only"))
		require.Empty(t, r.URL.Query().Get("consumers"))
		response, err := http.Get(server.MonitorURL() + r.URL.RequestURI())
		require.NoError(t, err)
		defer response.Body.Close()
		var page map[string]any
		require.NoError(t, json.NewDecoder(response.Body).Decode(&page))
		page["now"] = before.State.FirstTime.Add(2 * time.Hour).Format(time.RFC3339Nano)
		require.NoError(t, json.NewEncoder(w).Encode(page))
	}))
	defer proxy.Close()
	text := metricsAt(t, proxy.URL)
	require.NotEmpty(t, readPath)
	values := metricValues(t, text)
	require.Equal(t, float64(1), values["envoy_waiting_items_metadata_read_ok"])
	require.Equal(t, float64(1), values["envoy_waiting_items_metadata_present"])
	require.Equal(t, float64(1), values["envoy_waiting_items_messages"])
	require.Equal(t, float64(before.State.Bytes), values["envoy_waiting_items_bytes"])
	require.Equal(t, float64(config.MaxBytes), values["envoy_waiting_items_limit_bytes"])
	require.Equal(t, float64(7200), values["envoy_waiting_items_oldest_age_seconds"])
	require.NotContains(t, text, "PRIVATE_ITEM_TEXT")
	require.NotContains(t, text, "opaque")
	require.NoError(t, js.DeleteMsg(config.Name, ack.Sequence))
	empty := metricValues(t, metricsAt(t, proxy.URL))
	require.Equal(t, float64(0), empty["envoy_waiting_items_messages"])
	require.Equal(t, float64(0), empty["envoy_waiting_items_oldest_age_seconds"])
	require.Equal(t, float64(1), empty["envoy_waiting_items_metadata_present"])
}

func waitingMetricsFixture(t *testing.T, age int, messages int, failure bool) string {
	t.Helper()
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failure {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		require.Equal(t, "/jsz?streams=true&config=true&stream-leader-only=true&limit=-1", r.URL.RequestURI())
		_, _ = fmt.Fprintf(w, `{"now":"2026-12-29T12:00:00Z","account_details":[{"stream_detail":[{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":{"messages":%d,"bytes":%d,"first_ts":%q}}]}]}`, messages, messages*100, time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).Add(-time.Duration(age)*time.Second).Format(time.RFC3339))
	}))
	defer endpoint.Close()
	return metricsAt(t, endpoint.URL)
}

func TestWaitingItemsMetricsDistinguishEmptyMissingAndFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, data    string
		status        int
		read, present float64
	}{
		{"empty", `{"now":"2026-12-29T12:00:00Z","account_details":[{"stream_detail":[{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":{"messages":0,"bytes":0,"first_ts":"0001-01-01T00:00:00Z"}}]}]}`, 200, 1, 1},
		{"no local leader", `{"now":"2026-12-29T12:00:00Z","account_details":[]}`, 200, 1, 0},
		{"failed", "private error body", 503, 0, 0},
		{"invalid", "not json", 200, 0, 0},
		{"no timestamp", `{"now":"2026-12-29T12:00:00Z","account_details":[{"stream_detail":[{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":{"messages":1}}]}]}`, 200, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				_, _ = fmt.Fprint(w, row.data)
			}))
			defer endpoint.Close()
			text := metricsAt(t, endpoint.URL)
			values := metricValues(t, text)
			require.Equal(t, row.read, values["envoy_waiting_items_metadata_read_ok"])
			require.Equal(t, row.present, values["envoy_waiting_items_metadata_present"])
			_, measured := values["envoy_waiting_items_messages"]
			require.Equal(t, row.present == 1, measured)
			require.NotContains(t, text, "private error")
		})
	}
	for _, wrong := range []string{"", "http://host/jsz", "http://name:password@host", "http://host?messages=true"} {
		_, err := core.WaitingItemsMetrics(wrong, http.DefaultClient)
		require.Error(t, err)
	}
	var stderr bytes.Buffer
	require.Equal(t, 2, core.WaitingItemsMetricsCommand(t.Context(), []string{"--monitor", "http://host"}, &stderr))
	require.Contains(t, stderr.String(), "--listen")
}

func TestWaitingItemsCollectorAlertInputsAreCurrent(t *testing.T) {
	var out strings.Builder
	out.WriteString("rule_files:\n  - delivery.rules.rendered.yaml\nevaluation_interval: 30s\ntests:\n")
	var served string
	for _, row := range []struct {
		name                     string
		age, messages            int
		failure                  bool
		alert, summary, compared string
		fires                    bool
	}{
		{"oldest beyond limit", 3601, 1, false, "envoy_waiting_items_old", "The oldest item has waited for a session-access answer for more than an hour.", "max(envoy_waiting_items_oldest_age_seconds)", true},
		{"control oldest at limit", 3600, 1, false, "envoy_waiting_items_old", "", "max(envoy_waiting_items_oldest_age_seconds)", false},
		{"control empty with old timestamp", 7200, 0, false, "envoy_waiting_items_old", "", "max(envoy_waiting_items_oldest_age_seconds)", false},
		{"bytes beyond limit", 0, 8, false, "envoy_waiting_items_near_full", "The waiting-items store has used more than 70 percent of its byte limit.", "max(envoy_waiting_items_bytes / envoy_waiting_items_limit_bytes)", true},
		{"control bytes at limit", 0, 7, false, "envoy_waiting_items_near_full", "", "max(envoy_waiting_items_bytes / envoy_waiting_items_limit_bytes)", false},
		{"metadata read fails", 0, 0, true, "envoy_waiting_items_unreadable", "No hub server reports readable waiting-items metadata.", "max(envoy_waiting_items_metadata_present)", true},
		{"control metadata readable", 0, 0, false, "envoy_waiting_items_unreadable", "", "max(envoy_waiting_items_metadata_present)", false},
	} {
		text := waitingMetricsFixture(t, row.age, row.messages, row.failure)
		values := metricValues(t, text)
		var names []string
		var types strings.Builder
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "# TYPE ") {
				types.WriteString(line + "\n")
			}
		}
		if types.Len() > len(served) {
			served = types.String()
		}
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		fmt.Fprintf(&out, "  - name: %q\n    interval: 30s\n    input_series:\n", row.name)
		for _, name := range names {
			fmt.Fprintf(&out, "      - series: '%s{pod=\"hub-0\",instance=\"127.0.0.1:7778\"}'\n        values: '%vx10'\n", name, values[name])
		}
		at := 0
		compared := values["envoy_waiting_items_oldest_age_seconds"]
		switch row.alert {
		case "envoy_waiting_items_near_full":
			compared = values["envoy_waiting_items_bytes"] / values["envoy_waiting_items_limit_bytes"]
		case "envoy_waiting_items_unreadable":
			at, compared = 300, values["envoy_waiting_items_metadata_present"]
		}
		fmt.Fprintf(&out, "    promql_expr_test:\n      - expr: %s\n        eval_time: %ds\n        exp_samples:\n          - labels: '{}'\n            value: %v\n    alert_rule_test:\n", row.compared, at, compared)
		for before := 0; before < at; before += 30 {
			fmt.Fprintf(&out, "      - {eval_time: %ds, alertname: %s, exp_alerts: []}\n", before, row.alert)
		}
		fmt.Fprintf(&out, "      - eval_time: %ds\n        alertname: %s\n", at, row.alert)
		if row.fires {
			fmt.Fprintf(&out, "        exp_alerts:\n          - exp_annotations:\n              summary: %s\n", row.summary)
		} else {
			out.WriteString("        exp_alerts: []\n")
		}
	}
	for path, text := range map[string]string{
		filepath.Join("..", "..", "alerts", "waiting-items-collector.test.yaml"): out.String(),
		filepath.Join("testdata", "waiting-items-served-series.txt"):             served,
	} {
		if *updateWaitingMetrics {
			require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
		}
		held, err := os.ReadFile(path)
		require.NoError(t, err, "run go test ./core -run '^TestWaitingItemsCollectorAlertInputsAreCurrent$' -update-waiting-items-metrics from packages/envoy/infra")
		require.Equal(t, text, string(held))
	}
}
