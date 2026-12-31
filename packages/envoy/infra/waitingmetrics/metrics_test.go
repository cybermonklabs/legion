package waitingmetrics_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/waitingmetrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

var update = flag.Bool("update", false, "rewrite the collector's served series and alert inputs")

func metricsAt(t *testing.T, endpoint, account string) (text, stderr string) {
	t.Helper()
	var logged bytes.Buffer
	handler, err := waitingmetrics.Handler(endpoint, account, &http.Client{Timeout: time.Second}, &logged)
	require.NoError(t, err)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, response.Code)
	return response.Body.String(), logged.String()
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
	text, stderr := metricsAt(t, proxy.URL, "$G")
	require.NotEmpty(t, readPath)
	require.Empty(t, stderr)
	values := metricValues(t, text)
	require.Equal(t, float64(1), values["envoy_waiting_items_metadata_read_ok"])
	require.Equal(t, float64(1), values["envoy_waiting_items_metadata_present"])
	require.Equal(t, float64(1), values["envoy_waiting_items_messages"])
	require.Equal(t, float64(before.State.Bytes), values["envoy_waiting_items_bytes"])
	require.Equal(t, float64(config.MaxBytes), values["envoy_waiting_items_limit_bytes"])
	require.Equal(t, float64(7200), values["envoy_waiting_items_oldest_age_seconds"])
	require.NotContains(t, text, "PRIVATE_ITEM_TEXT")
	require.NotContains(t, text, "opaque")
	elsewhere, _ := metricsAt(t, proxy.URL, "STORE")
	require.Equal(t, map[string]float64{
		"envoy_waiting_items_metadata_read_ok": 1,
		"envoy_waiting_items_metadata_present": 0,
	}, metricValues(t, elsewhere))
	require.NoError(t, js.DeleteMsg(config.Name, ack.Sequence))
	emptied, _ := metricsAt(t, proxy.URL, "$G")
	empty := metricValues(t, emptied)
	require.Equal(t, float64(0), empty["envoy_waiting_items_messages"])
	require.Equal(t, float64(0), empty["envoy_waiting_items_oldest_age_seconds"])
	require.Equal(t, float64(1), empty["envoy_waiting_items_metadata_present"])
}

func monitorPage(accounts ...string) string {
	return `{"now":"2026-12-29T12:00:00Z","account_details":[` + strings.Join(accounts, ",") + `]}`
}

func accountDetail(id string, streams ...string) string {
	return fmt.Sprintf(`{"name":%q,"id":%q,"stream_detail":[%s]}`, id, id, strings.Join(streams, ","))
}

func storeDetail(messages, age int) string {
	first := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).Add(-time.Duration(age) * time.Second).Format(time.RFC3339)
	return fmt.Sprintf(`{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":{"messages":%d,"bytes":%d,"first_ts":%q}}`, messages, messages*100, first)
}

func monitorAnswering(t *testing.T, status int, body string) string {
	t.Helper()
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if uri := r.URL.RequestURI(); uri != "/jsz?streams=true&config=true&stream-leader-only=true&limit=-1" {
			t.Errorf("the collector asked for %s", uri)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(monitor.Close)
	return monitor.URL
}

func TestWaitingItemsMetricsDistinguishEmptyMissingMisplacedAndFailed(t *testing.T) {
	t.Parallel()
	const noTimestamp = `{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":{"messages":1}}`
	unread := map[string]float64{"envoy_waiting_items_metadata_read_ok": 0, "envoy_waiting_items_metadata_present": 0}
	absent := map[string]float64{"envoy_waiting_items_metadata_read_ok": 1, "envoy_waiting_items_metadata_present": 0}
	held := func(messages, age float64) map[string]float64 {
		return map[string]float64{
			"envoy_waiting_items_metadata_read_ok":   1,
			"envoy_waiting_items_metadata_present":   1,
			"envoy_waiting_items_messages":           messages,
			"envoy_waiting_items_bytes":              messages * 100,
			"envoy_waiting_items_limit_bytes":        1000,
			"envoy_waiting_items_oldest_age_seconds": age,
		}
	}
	for _, row := range []struct {
		name, body string
		status     int
		want       map[string]float64
		reason     string
	}{
		{"empty", monitorPage(accountDetail("STORE", storeDetail(0, 7200))), 200, held(0, 0), ""},
		{"no local leader", monitorPage(accountDetail("STORE")), 200, absent, ""},
		{"no such account", monitorPage(), 200, absent, ""},
		{"in another account", monitorPage(accountDetail("STORE"), accountDetail("JETSTREAM", storeDetail(3, 7200))), 200, absent, ""},
		{"in both accounts", monitorPage(accountDetail("JETSTREAM", storeDetail(3, 7200)), accountDetail("STORE", storeDetail(1, 60))), 200, held(1, 60), ""},
		{"twice in the account", monitorPage(accountDetail("STORE", storeDetail(1, 60), storeDetail(1, 60))), 200, unread, "the waiting-items metadata is incomplete or repeated"},
		{"no timestamp", monitorPage(accountDetail("STORE", noTimestamp)), 200, unread, "the waiting-items metadata is incomplete or repeated"},
		{"no JetStream", `{"now":"2026-12-29T12:00:00Z","disabled":true}`, 200, unread, "the endpoint supplied no active JetStream metadata"},
		{"failed", "private text", 503, unread, "the metadata endpoint answered 503"},
		{"not JSON", "private text", 200, unread, "the metadata answer does not decode"},
		{"another form", `{"now":"private text"}`, 200, unread, "the metadata answer does not decode"},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, stderr := metricsAt(t, monitorAnswering(t, row.status, row.body), "STORE")
			require.Equal(t, row.want, metricValues(t, text))
			want := ""
			if row.reason != "" {
				want = "waiting-items-metrics: the metadata read failed: " + row.reason + "\n"
			}
			require.Equal(t, want, stderr)
			require.NotContains(t, text, "private text")
		})
	}
	for _, wrong := range []string{"", "http://host/jsz", "http://name:password@host", "http://host?messages=true"} {
		_, err := waitingmetrics.Handler(wrong, "STORE", http.DefaultClient, io.Discard)
		require.Error(t, err)
	}
}

func TestWaitingItemsMetricsCommandNeedsEachFlag(t *testing.T) {
	t.Parallel()
	flags := map[string]string{"--monitor": "http://host", "--account": "STORE", "--listen": "127.0.0.1:0"}
	for missing := range flags {
		var args []string
		for name, value := range flags {
			if name != missing {
				args = append(args, name, value)
			}
		}
		var stderr bytes.Buffer
		require.Equal(t, 2, waitingmetrics.Command(t.Context(), args, &stderr), "without %s", missing)
		require.Contains(t, stderr.String(), "usage: envoy-infra waiting-items-metrics")
		require.Contains(t, stderr.String(), missing)
	}
}

func TestWaitingItemsCollectorAlertInputsAreCurrent(t *testing.T) {
	t.Parallel()
	const (
		oldest = "max(envoy_waiting_items_oldest_age_seconds)"
		filled = "max(envoy_waiting_items_bytes / envoy_waiting_items_limit_bytes)"
		leader = "max(envoy_waiting_items_metadata_present)"
		absent = "absent(envoy_waiting_items_metadata_present)"

		old        = "The oldest item has been in the waiting-items store for more than an hour."
		nearFull   = "The waiting-items store has used more than 70 percent of its byte limit."
		unreadable = "No hub server reports readable waiting-items metadata."
	)
	var out strings.Builder
	out.WriteString("rule_files:\n  - delivery.rules.rendered.yaml\nevaluation_interval: 30s\ntests:\n")
	var served string
	for _, row := range []struct {
		name                     string
		age, messages            int
		failure                  bool
		nonleaders               int
		samples                  string
		alert, summary, compared string
		at                       int
		fires                    bool
	}{
		{"oldest beyond limit", 3601, 1, false, 0, "x10", "envoy_waiting_items_old", old, oldest, 0, true},
		{"control oldest at limit", 3600, 1, false, 0, "x10", "envoy_waiting_items_old", old, oldest, 0, false},
		{"control empty with old timestamp", 7200, 0, false, 0, "x10", "envoy_waiting_items_old", old, oldest, 0, false},
		{"bytes beyond limit", 0, 8, false, 0, "x10", "envoy_waiting_items_near_full", nearFull, filled, 0, true},
		{"control bytes at limit", 0, 7, false, 0, "x10", "envoy_waiting_items_near_full", nearFull, filled, 0, false},
		{"metadata read fails", 0, 0, true, 0, "x10", "envoy_waiting_items_unreadable", unreadable, leader, 300, true},
		{"control metadata readable", 0, 0, false, 0, "x10", "envoy_waiting_items_unreadable", unreadable, leader, 300, false},
		{"collector ends and its series are absent", 0, 0, false, 0, " stale", "envoy_waiting_items_unreadable", unreadable, absent, 330, true},
		{"control one leader of three servers", 0, 0, false, 2, "x10", "envoy_waiting_items_unreadable", unreadable, leader, 300, false},
	} {
		status, body := http.StatusOK, monitorPage(accountDetail("STORE", storeDetail(row.messages, row.age)))
		if row.failure {
			status, body = http.StatusServiceUnavailable, ""
		}
		text, _ := metricsAt(t, monitorAnswering(t, status, body), "STORE")
		pods := []map[string]float64{metricValues(t, text)}
		for range row.nonleaders {
			other, _ := metricsAt(t, monitorAnswering(t, http.StatusOK, monitorPage(accountDetail("STORE"))), "STORE")
			pods = append(pods, metricValues(t, other))
		}
		var types strings.Builder
		for line := range strings.Lines(text) {
			if strings.HasPrefix(line, "# TYPE ") {
				types.WriteString(line)
			}
		}
		served = types.String()
		fmt.Fprintf(&out, "  - name: %q\n    interval: 30s\n    input_series:\n", row.name)
		for pod, values := range pods {
			for _, name := range slices.Sorted(maps.Keys(values)) {
				fmt.Fprintf(&out, "      - series: '%s{pod=\"hub-%d\",instance=\"127.0.0.1:7778\"}'\n        values: '%v%s'\n", name, pod, values[name], row.samples)
			}
		}
		value := map[string]float64{
			oldest: pods[0]["envoy_waiting_items_oldest_age_seconds"],
			filled: pods[0]["envoy_waiting_items_bytes"] / pods[0]["envoy_waiting_items_limit_bytes"],
			leader: pods[0]["envoy_waiting_items_metadata_present"],
			absent: 1,
		}[row.compared]
		fmt.Fprintf(&out, "    promql_expr_test:\n      - expr: %s\n        eval_time: %ds\n        exp_samples:\n          - labels: '{}'\n            value: %v\n    alert_rule_test:\n", row.compared, row.at, value)
		for before := 0; before < row.at; before += 30 {
			fmt.Fprintf(&out, "      - {eval_time: %ds, alertname: %s, exp_alerts: []}\n", before, row.alert)
		}
		fmt.Fprintf(&out, "      - eval_time: %ds\n        alertname: %s\n", row.at, row.alert)
		if row.fires {
			fmt.Fprintf(&out, "        exp_alerts:\n          - exp_annotations:\n              summary: %s\n", row.summary)
		} else {
			out.WriteString("        exp_alerts: []\n")
		}
	}
	for path, text := range map[string]string{
		filepath.Join("..", "..", "alerts", "waiting-items-collector.test.yaml"): out.String(),
		filepath.Join("testdata", "served-series.txt"):                           served,
	} {
		if *update {
			require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
		}
		current, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, text, string(current), "run go test ./waitingmetrics -run '^TestWaitingItemsCollectorAlertInputsAreCurrent$' -update from packages/envoy/infra")
	}
}
