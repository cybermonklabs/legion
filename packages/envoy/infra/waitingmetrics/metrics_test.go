package waitingmetrics_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/waitingmetrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from the series that the collector serves")

func metricsAt(t *testing.T, endpoint, account string) (text, stderr string) {
	t.Helper()
	var logged bytes.Buffer
	handler, err := waitingmetrics.Handler(endpoint, account, &logged)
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
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := http.Get(server.MonitorURL() + r.URL.RequestURI())
		if err != nil {
			t.Errorf("read the hub's monitoring port: %v", err)
			return
		}
		defer response.Body.Close()
		var page map[string]any
		if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
			t.Errorf("decode the hub's metadata: %v", err)
			return
		}
		page["now"] = before.State.FirstTime.Add(2 * time.Hour).Format(time.RFC3339Nano)
		if err := json.NewEncoder(w).Encode(page); err != nil {
			t.Errorf("answer the collector: %v", err)
		}
	}))
	defer proxy.Close()
	text, stderr := metricsAt(t, proxy.URL, "$G")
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

func storeState(state string) string {
	return `{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":` + state + `}`
}

func storeDetail(messages, age int) string {
	first := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC).Add(-time.Duration(age) * time.Second).Format(time.RFC3339)
	return storeState(fmt.Sprintf(`{"messages":%d,"bytes":%d,"first_ts":%q}`, messages, messages*100, first))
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
		{"no timestamp", monitorPage(accountDetail("STORE", storeState(`{"messages":1,"bytes":100}`))), 200, unread, "the waiting-items metadata is incomplete or repeated"},
		{"no item count", monitorPage(accountDetail("STORE", storeState(`{"bytes":100,"first_ts":"2026-12-29T11:00:00Z"}`))), 200, unread, "the waiting-items metadata is incomplete or repeated"},
		{"no byte count", monitorPage(accountDetail("STORE", storeState(`{"messages":1,"first_ts":"2026-12-29T11:00:00Z"}`))), 200, unread, "the waiting-items metadata is incomplete or repeated"},
		{"negative item count", monitorPage(accountDetail("STORE", storeState(`{"messages":-1,"bytes":100,"first_ts":"2026-12-29T11:00:00Z"}`))), 200, unread, "the waiting-items metadata is incomplete or repeated"},
		{"negative byte count", monitorPage(accountDetail("STORE", storeState(`{"messages":1,"bytes":-1,"first_ts":"2026-12-29T11:00:00Z"}`))), 200, unread, "the waiting-items metadata is incomplete or repeated"},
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
		_, err := waitingmetrics.Handler(wrong, "STORE", io.Discard)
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
	}
}

func TestTheCollectorServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	text, _ := metricsAt(t, monitorAnswering(t, http.StatusOK, monitorPage(accountDetail("STORE", storeDetail(1, 60)))), "STORE")
	var served strings.Builder
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "# TYPE ") {
			served.WriteString(line)
		}
	}
	path := filepath.Join("testdata", "served-series.txt")
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(served.String()), 0o644))
	}
	listed, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(listed), served.String(), "go test ./waitingmetrics -run '^TestTheCollectorServesEverySeriesOfItsList$' -update writes %s again from packages/envoy/infra", path)
}
