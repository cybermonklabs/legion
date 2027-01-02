package podview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

const (
	podA = "agent-session-a"
	podB = "agent-session-b"
)

// fakePrometheus answers each instant query by the first of its metric names that the query
// names, with the samples given for it.
func fakePrometheus(t *testing.T, answers map[string][]map[string]any, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if !strings.HasSuffix(r.URL.Path, "/v1/projects/example-project/location/global/prometheus/api/v1/query") {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		result := answerTo(answers, r.PostForm.Get("query"))
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	}))
}

func answerTo(answers map[string][]map[string]any, query string) []map[string]any {
	for _, key := range orderedKeys {
		if strings.Contains(query, key) {
			return answers[key]
		}
	}
	return []map[string]any{}
}

// orderedKeys tell the queries apart, most particular first.
var orderedKeys = []string{
	"kube_customresource_sandbox_info", "kube_pod_labels", "example_guest_used", "example_guest_total",
	"example_oom_kills", "waiting_reason", "kube_pod_status_phase", "increase(", "restart_count",
	"cpu_core_usage_time", "cpu_limit_cores", "memory_used_bytes", "memory_limit_bytes",
	"pod_volume_used_bytes", "pod_volume_total_bytes", "example_evictions",
}

func sample(labels map[string]string, value string) map[string]any {
	return map[string]any{"metric": labels, "value": []any{1797960000.0, value}}
}

// exampleLocations is the one cluster and namespace the tests' readers read pods in.
var exampleLocations = []Location{{Cluster: "example-cluster", Namespace: "example-sessions"}}

func boundSession(id, pod string) Session {
	return Session{ID: id, Binding: Binding{Pod: pod, Location: exampleLocations[0]}}
}

// located is a system metric's labels of pod in exampleLocations.
func located(pod string) map[string]string {
	return map[string]string{"project_id": "example-project", "cluster_name": "example-cluster", "namespace_name": "example-sessions", "pod_name": pod}
}

// stated is a kube-state-metrics series' labels of pod in exampleLocations, with extra beside them.
func stated(pod string, extra map[string]string) map[string]string {
	labels := map[string]string{"project_id": "example-project", "cluster": "example-cluster", "namespace": "example-sessions", "pod": pod}
	for key, value := range extra {
		labels[key] = value
	}
	return labels
}

// fakeBigQuery answers a query of the calls table and of the spend table, each first as an
// unfinished job that one poll finishes; without schema, the finished answer has none, as an
// answer that is no result.
func fakeBigQuery(t *testing.T, queries *atomic.Int32, schema bool) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	pending := map[string]string{}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var rows []any
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/bigquery/v2/projects/example-project/queries":
			queries.Add(1)
			body, _ := io.ReadAll(r.Body)
			var request struct {
				Query           string `json:"query"`
				QueryParameters []struct {
					ParameterValue struct {
						ArrayValues []struct{ Value string } `json:"arrayValues"`
					} `json:"parameterValue"`
				} `json:"queryParameters"`
			}
			if err := json.Unmarshal(body, &request); err != nil || len(request.QueryParameters) != 1 {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			job := fmt.Sprintf("job-%d", len(pending))
			pending[job] = request.Query
			_ = json.NewEncoder(w).Encode(map[string]any{"jobComplete": false,
				"jobReference": map[string]string{"projectId": "example-project", "jobId": job, "location": "US"}})
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/bigquery/v2/projects/example-project/queries/"):
			query := pending[strings.TrimPrefix(r.URL.Path, "/bigquery/v2/projects/example-project/queries/")]
			switch {
			case strings.Contains(query, "`example-project.calls.gateway`"):
				rows = []any{map[string]any{"f": []any{map[string]any{"v": "session-a"}, map[string]any{"v": "1797959700000000"}}}}
			case strings.Contains(query, "`example-project.spend.why`"):
				rows = []any{map[string]any{"f": []any{map[string]any{"v": "session-a"}, map[string]any{"v": "804.28"}}}}
			default:
				http.Error(w, "unknown job", http.StatusNotFound)
				return
			}
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		answer := map[string]any{"jobComplete": true, "rows": rows}
		if schema {
			answer["schema"] = map[string]any{"fields": []any{map[string]string{"name": "id"}, map[string]string{"name": "value"}}}
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
}

func TestMonitoringSkipsNonfiniteSamples(t *testing.T) {
	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"cpu_core_usage_time": {
			sample(located(podA), "0.5"),
			sample(located(podA), "NaN"),
			sample(located(podA), "+Inf"),
			sample(located(podA), "-Inf"),
		},
	}, &calls)
	defer prometheus.Close()
	reader := New(t.Context(), Config{Project: "example-project", MonitoringAPI: prometheus.URL}, prometheus.Client(), time.Now, nil)
	got, err := reader.instantQuery(t.Context(), "cpu_core_usage_time", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].value != 0.5 {
		t.Fatalf("samples = %v, want only the finite value 0.5", got)
	}
}

func TestBigQueryRejectsNonfiniteSpend(t *testing.T) {
	for _, usd := range []string{"NaN", "+Inf", "-Inf"} {
		t.Run(usd, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/bigquery/v2/projects/example-project/queries" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"jobComplete":true,"jobReference":{"jobId":"spend"},"schema":{"fields":[{"name":"root_session_id"},{"name":"f0_"}]},"rows":[{"f":[{"v":"session-a"},{"v":%q}]}]}`, usd)
			}))
			defer server.Close()
			reader := &Reader{cfg: Config{SpendTable: "example-project.spend.why", BigQueryAPI: server.URL}, client: server.Client()}
			got, err := reader.readSpend(t.Context(), []string{"session-a"})
			if err == nil {
				t.Fatalf("spend = %v, want a read error for %s", got, usd)
			}
		})
	}
}

func TestBigQueryRequestKeepsItsWireForm(t *testing.T) {
	for _, row := range []struct {
		name   string
		ids    []string
		values string
	}{
		{"null input", nil, "[]"},
		{"empty input", []string{}, "[]"},
		{"ids", []string{"session-a", "<session>&"}, `[{"value":"session-a"},{"value":"\u003csession\u003e\u0026"}]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				want := `{"maxResults":10000,"parameterMode":"NAMED","query":"SELECT \u003cids\u003e","queryParameters":[{"name":"ids","parameterType":{"arrayType":{"type":"STRING"},"type":"ARRAY"},"parameterValue":{"arrayValues":` + row.values + `}}],"timeoutMs":10000,"useLegacySql":false}`
				if string(body) != want {
					t.Errorf("BigQuery request = %s, want %s", body, want)
				}
				_, _ = io.WriteString(w, `{"jobComplete":true,"jobReference":{"jobId":"job"},"schema":{}}`)
			}))
			defer server.Close()
			reader := &Reader{cfg: Config{BigQueryAPI: server.URL}, client: server.Client()}
			if _, err := reader.bigQuery(t.Context(), "example-project", "SELECT <ids>", row.ids); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAReadJoinsEachSessionsPodSeriesSpendAndLastTurn(t *testing.T) {
	var seriesCalls, queries atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"kube_pod_status_phase": {sample(stated(podA, map[string]string{"phase": "Running"}), "1"),
			sample(stated(podB, map[string]string{"phase": "Running"}), "1")},
		"increase(":              {sample(located(podB), "1")},
		"restart_count":          {sample(located(podA), "0"), sample(located(podB), "3")},
		"cpu_core_usage_time":    {sample(located(podA), "0.5")},
		"cpu_limit_cores":        {sample(located(podA), "4")},
		"memory_used_bytes":      {sample(located(podA), "692527104")},
		"memory_limit_bytes":     {sample(located(podA), "17179869184")},
		"pod_volume_used_bytes":  {sample(located(podA), "26402816")},
		"pod_volume_total_bytes": {sample(located(podA), "52521566208")},
	}, &seriesCalls)
	defer prometheus.Close()
	bigQuery := fakeBigQuery(t, &queries, true)
	defer bigQuery.Close()

	database := storetest.Open(t)
	var before, after time.Time
	if err := database.Pool.QueryRow(t.Context(), "select clock_timestamp()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	reader := New(context.Background(), Config{
		Project: "example-project", SpendTable: "example-project.spend.why", CallsTable: "example-project.calls.gateway",
		Locations: exampleLocations, MonitoringAPI: prometheus.URL, BigQueryAPI: bigQuery.URL,
	}, prometheus.Client(), func() time.Time { return now }, database.Pool)
	sessions := []Session{boundSession("session-a", podA), boundSession("session-b", podB)}

	first, err := reader.Read(context.Background(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	a, b := first[0], first[1]
	if a.State != StateRunning || b.State != StateRestarting || *b.Restarts != 3 {
		t.Fatalf("states = %s, %s (b restarts %v), want running and restarting with 3", a.State, b.State, b.Restarts)
	}
	if *a.CPUCores != 0.5 || *a.CPULimitCores != 4 || *a.MemoryBytes != 692527104 || *a.MemoryLimit != 17179869184 ||
		*a.DiskBytes != 26402816 || *a.DiskLimit != 52521566208 {
		t.Fatalf("a's use = %+v, want the samples", a)
	}
	if b.CPUCores != nil || b.MemoryBytes != nil || b.DiskBytes != nil {
		t.Fatalf("b, with no usage series, = %+v, want no figure", b)
	}
	if !strings.HasPrefix(a.LogsURL, "https://console.cloud.google.com/logs/query;query=") ||
		!strings.Contains(a.LogsURL, url.QueryEscape(`resource.labels.pod_name="`+podA+`"`)) || !strings.HasSuffix(a.LogsURL, "?project=example-project") {
		t.Fatalf("a's logs address = %q", a.LogsURL)
	}
	if !a.MeasuredAt.Equal(now) || a.SpendUSD != nil || a.LastTurnAt != nil || !a.TurnsReadAt.IsZero() {
		t.Fatalf("a's first reading = %+v, want the series read now and no spend or turn before the background read ends", a)
	}

	reader.Wait()
	if err := database.Pool.QueryRow(t.Context(), "select clock_timestamp()").Scan(&after); err != nil {
		t.Fatal(err)
	}
	second, err := reader.Read(context.Background(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	a, b = second[0], second[1]
	if a.SpendUSD == nil || *a.SpendUSD != 804.28 || a.SpendReadAt.Before(before) || a.SpendReadAt.After(after) {
		t.Fatalf("a's spend = %v at %s, want 804.28 read between %s and %s", a.SpendUSD, a.SpendReadAt, before, after)
	}
	if b.SpendUSD == nil || *b.SpendUSD != 0 || !b.SpendReadAt.Equal(a.SpendReadAt) {
		t.Fatalf("b's spend = %v at %s, want 0 as of a's spend snapshot", b.SpendUSD, b.SpendReadAt)
	}
	if a.LastTurnAt == nil || !a.LastTurnAt.Equal(time.UnixMicro(1797959700000000)) || b.LastTurnAt != nil ||
		!b.TurnsReadAt.Equal(a.TurnsReadAt) || b.TurnsReadAt.Before(before) || b.TurnsReadAt.After(after) {
		t.Fatalf("turns = %v and %v (read %s), want a's call and none of b's", a.LastTurnAt, b.LastTurnAt, b.TurnsReadAt)
	}
	if got := seriesCalls.Load(); got != 10 {
		t.Fatalf("series queries = %d, want 10: the second read is inside SeriesTTL", got)
	}
	if got := queries.Load(); got != 2 {
		t.Fatalf("BigQuery queries = %d, want 2: one of each table", got)
	}
}

// A finished answer with no schema is no result: the read keeps nothing, so the view shows the
// spend and the last turn as not read rather than as zero, and the next read starts no sooner
// than its ttl after the failed one.
func TestAnAnswerWithNoSchemaLeavesTheValuesUnread(t *testing.T) {
	var seriesCalls, queries atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{}, &seriesCalls)
	defer prometheus.Close()
	bigQuery := fakeBigQuery(t, &queries, false)
	defer bigQuery.Close()
	now := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	reader := New(context.Background(), Config{
		Project: "example-project", SpendTable: "example-project.spend.why", CallsTable: "example-project.calls.gateway",
		Locations: exampleLocations, MonitoringAPI: prometheus.URL, BigQueryAPI: bigQuery.URL,
	}, prometheus.Client(), clock, storetest.Open(t).Pool)
	sessions := []Session{boundSession("session-a", podA)}
	if _, err := reader.Read(context.Background(), sessions); err != nil {
		t.Fatal(err)
	}
	reader.Wait()
	now = now.Add(TurnsTTL / 2)
	readings, err := reader.Read(context.Background(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	reader.Wait()
	if a := readings[0]; a.SpendUSD != nil || !a.SpendReadAt.IsZero() || a.LastTurnAt != nil || !a.TurnsReadAt.IsZero() {
		t.Fatalf("reading after failed reads = %+v, want spend and last turn unread", a)
	}
	if got := queries.Load(); got != 2 {
		t.Fatalf("BigQuery queries = %d, want 2: no read starts again within its ttl of a failed one", got)
	}
}

func TestStoredReadingsAreThoseOfAFinishedReadAlone(t *testing.T) {
	var seriesCalls, queries atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{}, &seriesCalls)
	defer prometheus.Close()
	bigQuery := fakeBigQuery(t, &queries, true)
	defer bigQuery.Close()
	now := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	cfg := Config{Project: "example-project", Locations: exampleLocations, MonitoringAPI: prometheus.URL, BigQueryAPI: bigQuery.URL}
	reader := New(t.Context(), cfg, prometheus.Client(), func() time.Time { return now }, nil)
	a, b := boundSession("session-a", podA), boundSession("session-b", podB)
	stored := func(reader *Reader, when string, want bool, sessions ...Session) []Reading {
		t.Helper()
		before := seriesCalls.Load()
		readings, got := reader.StoredReadings(sessions)
		if got != want {
			t.Errorf("%s the readings are from memory: %t, want %t", when, got, want)
		}
		if asked := seriesCalls.Load() - before; asked != 0 {
			t.Errorf("%s the stored readings asked Monitoring %d times, want never", when, asked)
		}
		return readings
	}
	stored(reader, "before the first read", false, a)
	read, err := reader.Read(t.Context(), []Session{a})
	if err != nil {
		t.Fatal(err)
	}
	if kept := stored(reader, "after a read", true, a); !reflect.DeepEqual(kept, read) {
		t.Errorf("the stored readings are %+v, want those of the read: %+v", kept, read)
	}
	stored(reader, "with a pod that is not read yet,", false, a, b)
	reader.seriesMu.Lock()
	stored(reader, "behind a lock", false, a)
	reader.seriesMu.Unlock()
	now = now.Add(SeriesTTL)
	stored(reader, "once they are too old,", false, a)

	cfg.SpendTable = "example-project.spend.why"
	spends := New(t.Context(), cfg, prometheus.Client(), func() time.Time { return now }, storetest.Open(t).Pool)
	if _, err := spends.Read(t.Context(), []Session{a}); err != nil {
		t.Fatal(err)
	}
	<-spends.metrics.refreshes.DoChan(spendMetric, func() (any, error) { return nil, nil })
	stored(spends, "with the spend in the database", false, a)
}

func TestAPodsStateIsItsEndBeforeItsPhase(t *testing.T) {
	for _, row := range []struct {
		series podSeries
		want   State
	}{
		{podSeries{phase: "Running"}, StateRunning},
		{podSeries{phase: "Pending"}, StatePending},
		{podSeries{phase: "Failed"}, StateEnded},
		{podSeries{}, StateUnknown},
		{podSeries{phase: "Running", restarted: true}, StateRestarting},
		{podSeries{phase: "Running", waiting: true}, StateRestarting},
		{podSeries{phase: "Running", restarted: true, killedForMemory: true}, StateKilledForMemory},
		{podSeries{phase: "Running", killedForMemory: true, evicted: true}, StateEvicted},
	} {
		if got := row.series.state(); got != row.want {
			t.Errorf("state of %+v = %s, want %s", row.series, got, row.want)
		}
	}
}

func TestAFailedSeriesReadFailsTheRead(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusForbidden)
	}))
	defer failing.Close()
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, MonitoringAPI: failing.URL}, failing.Client(), time.Now, nil)
	if _, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA)}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("read = %v, want the 403", err)
	}
}

// A read whose caller gives up before it answers returns the caller's error, also where it would
// answer every pod from the series an earlier read keeps, whether the caller gave up before the
// read began or while it looked up the kept series.
func TestACancelledReadReturnsItsCallersError(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{false, true} {
		var calls atomic.Int32
		prometheus := fakePrometheus(t, map[string][]map[string]any{
			"kube_pod_status_phase": {sample(stated(podA, map[string]string{"phase": "Running"}), "1")},
		}, &calls)
		t.Cleanup(prometheus.Close)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		var reading atomic.Bool
		clock := func() time.Time {
			if during && reading.Load() {
				cancel()
			}
			return time.Now()
		}
		reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, MonitoringAPI: prometheus.URL}, prometheus.Client(), clock, nil)
		sessions := []Session{boundSession("session-a", podA)}
		if _, err := reader.Read(context.Background(), sessions); err != nil {
			t.Fatal(err)
		}
		reading.Store(true)
		if !during {
			cancel()
		}
		if readings, err := reader.Read(ctx, sessions); !errors.Is(err, context.Canceled) {
			t.Errorf("a read of kept series whose caller gave up (during the read: %t) = %+v, %v; want %v", during, readings, err, context.Canceled)
		}
	}
}

func TestTheEvictionCountersNameTheEvictedPods(t *testing.T) {
	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"kube_pod_status_phase": {sample(stated(podA, map[string]string{"phase": "Running"}), "1")},
		"example_evictions":     {sample(map[string]string{"project_id": "example-project", "pod": podA, "cluster_name": "example-cluster", "namespace": "example-sessions"}, "1")},
	}, &calls)
	defer prometheus.Close()
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, Evictions: []string{"example_evictions"},
		MonitoringAPI: prometheus.URL}, prometheus.Client(), time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA)})
	if err != nil {
		t.Fatal(err)
	}
	if readings[0].State != StateEvicted {
		t.Fatalf("state = %s, want evicted", readings[0].State)
	}
}

func TestKubeletEvictionsUseThePodResourceLabels(t *testing.T) {
	prometheus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		query := r.PostForm.Get("query")
		result := []map[string]any{}
		switch {
		case strings.Contains(query, "kube_pod_status_phase"):
			result = append(result, sample(stated(podA, map[string]string{"phase": "Running"}), "1"))
		case strings.Contains(query, `example_evictions{pod_name=~`) && strings.Contains(query, `namespace_name="example-sessions"`):
			result = append(result, sample(map[string]string{"project_id": "example-project", "pod": podA, "cluster_name": "example-cluster", "namespace": "example-sessions"}, "1"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	}))
	t.Cleanup(prometheus.Close)
	reader := New(t.Context(), Config{Project: "example-project", Locations: exampleLocations, Evictions: []string{"example_evictions"},
		MonitoringAPI: prometheus.URL}, prometheus.Client(), time.Now, nil)
	readings, err := reader.Read(t.Context(), []Session{boundSession("session-a", podA)})
	if err != nil {
		t.Fatal(err)
	}
	if readings[0].State != StateEvicted {
		t.Fatalf("state = %s, want evicted from the Kubernetes pod event", readings[0].State)
	}
}

// A pod reads as killed for memory when the kill counter names one of its containers' runtime ids;
// the read joins the kills to the pod by kube_pod_container_info's container_id, never by the pod
// alone, so a restart of another container counts for nothing.
func TestTheOOMKillCounterNamesThePodByItsContainersID(t *testing.T) {
	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"kube_pod_status_phase": {sample(stated(podA, map[string]string{"phase": "Running"}), "1"),
			sample(stated(podB, map[string]string{"phase": "Running"}), "1")},
		"example_oom_kills": {sample(map[string]string{"project_id": "example-project", "pod": podA, "cluster": "example-cluster", "exported_namespace": "example-sessions"}, "1")},
	}, &calls)
	defer prometheus.Close()
	var (
		mu    sync.Mutex
		asked []string
	)
	recording := &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		if form, err := url.ParseQuery(string(body)); err == nil && strings.Contains(form.Get("query"), "example_oom_kills") {
			mu.Lock()
			asked = append(asked, form.Get("query"))
			mu.Unlock()
		}
		request.Body = io.NopCloser(strings.NewReader(string(body)))
		return http.DefaultTransport.RoundTrip(request)
	})}
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, OOMKills: "example_oom_kills",
		MonitoringAPI: prometheus.URL}, recording, time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA), boundSession("session-b", podB)})
	if err != nil {
		t.Fatal(err)
	}
	if readings[0].State != StateKilledForMemory || readings[1].State != StateRunning {
		t.Fatalf("states = %s, %s, want killed_for_memory and running", readings[0].State, readings[1].State)
	}
	if len(asked) != 1 || !strings.Contains(asked[0], `kube_pod_container_info{pod=~`) ||
		!strings.Contains(asked[0], `and on (container_id) (sum by (container_id) (sum_over_time(example_oom_kills{project_id="example-project",cluster_name="example-cluster"}[1h])) > 0)`) {
		t.Fatalf("the OOM read asked %q, want kube_pod_container_info joined on container_id to the kills of the last hour", asked)
	}
}

// With a disk volume named, the disk reads select that volume's claim alone, an ephemeral one
// included, so a Docker sidecar's claim beside it counts for nothing.
func TestTheDiskIsTheNamedVolumesClaim(t *testing.T) {
	var calls atomic.Int32
	work := located(podA)
	work["volume_name"], work["persistentvolumeclaim_name"] = "work", podA+"-work"
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"pod_volume_used_bytes":  {sample(work, "26402816")},
		"pod_volume_total_bytes": {sample(work, "52521566208")},
	}, &calls)
	defer prometheus.Close()
	var (
		mu    sync.Mutex
		asked []string
	)
	recording := &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		if form, err := url.ParseQuery(string(body)); err == nil && strings.Contains(form.Get("query"), "pod_volume_") {
			mu.Lock()
			asked = append(asked, form.Get("query"))
			mu.Unlock()
		}
		request.Body = io.NopCloser(strings.NewReader(string(body)))
		return http.DefaultTransport.RoundTrip(request)
	})}
	reader := New(context.Background(), Config{Project: "example-project", Locations: exampleLocations, DiskVolume: "work", MonitoringAPI: prometheus.URL}, recording, time.Now, nil)
	readings, err := reader.Read(context.Background(), []Session{boundSession("session-a", podA)})
	if err != nil {
		t.Fatal(err)
	}
	if a := readings[0]; a.DiskBytes == nil || *a.DiskBytes != 26402816 || a.DiskLimit == nil || *a.DiskLimit != 52521566208 {
		t.Fatalf("disk = %v of %v, want the work claim's figures", a.DiskBytes, a.DiskLimit)
	}
	if len(asked) != 2 || !strings.Contains(asked[0], `,volume_name="work"}`) || !strings.Contains(asked[1], `,volume_name="work"}`) {
		t.Fatalf("the disk reads asked %q, want each held to volume_name=\"work\"", asked)
	}
}

func TestBindingsUseOnlyTheProtectedExporterAndWholeLocation(t *testing.T) {
	var calls atomic.Int32
	other := Location{Cluster: "other-cluster", Namespace: "other-sessions"}
	binding := func(pod, id string, location Location, replace map[string]string) map[string]any {
		labels := map[string]string{
			"project_id": "example-project", "job": "pod-owner-metrics", "namespace": "pod-owner-metrics",
			"cluster": location.Cluster, "exported_namespace": location.Namespace, "pod": pod, "recorded_omp_session": id,
			"label_owner": "ara",
		}
		for key, value := range replace {
			labels[key] = value
		}
		return sample(labels, "1")
	}
	here := exampleLocations[0]
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"kube_customresource_sandbox_info": {
			sample(map[string]string{"project_id": "example-project", "cluster": here.Cluster, "namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "podview_exporter_health": "1"}, "1"),
			sample(map[string]string{"project_id": "example-project", "cluster": other.Cluster, "namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "podview_exporter_health": "1"}, "1"),
			binding(podA, "session-a", here, nil),
			binding(podA, "session-b fan-key", other, nil),
			binding(podB, "too many pieces", here, nil),
			binding(podB, "", here, nil),
			binding(podB, "wrong-job", here, map[string]string{"job": "forged"}),
			binding(podB, "wrong-collector-namespace", here, map[string]string{"namespace": "forged"}),
			binding(podB, "wrong-project", here, map[string]string{"project_id": "another-project"}),
			binding(podB, "wrong-pair", Location{Cluster: here.Cluster, Namespace: other.Namespace}, nil),
			binding(podB, "ambiguous-session", here, nil),
			binding(podB, "ambiguous-session", other, nil),
		},
		"kube_pod_labels": {
			binding(podA, "", here, map[string]string{"label_agent_session_owner": "ara"}),
			binding(podA, "", other, map[string]string{"label_agent_session_owner": "somebody-else"}),
		},
	}, &calls)
	defer prometheus.Close()
	client := &http.Client{Transport: roundtrip.Func(func(request *http.Request) (*http.Response, error) {
		body, err := request.GetBody()
		if err != nil {
			return nil, err
		}
		defer body.Close()
		raw, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, err
		}
		query := form.Get("query")
		for _, at := range []Location{here, other} {
			selector := `,cluster="` + at.Cluster + `",exported_namespace="` + at.Namespace + `"`
			// A timestamp of a vector expression is its evaluation time, not its scrape time.
			rawTimestamp := `timestamp\([a-z_]+\{[^}]+` + regexp.QuoteMeta(selector) + `[^}]*\}\) == on `
			if !regexp.MustCompile(rawTimestamp).MatchString(query) {
				t.Errorf("location %v has no freshness check against a bare metric selector: %s", at, query)
			}
		}
		for _, clause := range []string{
			`{project_id="example-project",namespace="pod-owner-metrics",job="pod-owner-metrics",cluster="example-cluster",exported_namespace="example-sessions"`,
			`{project_id="example-project",namespace="pod-owner-metrics",job="pod-owner-metrics",cluster="other-cluster",exported_namespace="other-sessions"`,
			`== on (project_id, location, cluster, namespace, job, instance) group_left()`,
			`timestamp(up{project_id="example-project",namespace="pod-owner-metrics",job="pod-owner-metrics"}) > time() - 90`,
			`up{project_id="example-project",namespace="pod-owner-metrics",job="pod-owner-metrics"} == 1`,
		} {
			if !strings.Contains(query, clause) {
				t.Errorf("query %q is missing %q", query, clause)
			}
		}
		return prometheus.Client().Transport.RoundTrip(request)
	})}
	reader := New(t.Context(), Config{
		Project: "example-project", Locations: []Location{here, other}, PersonDomain: "example.com", MonitoringAPI: prometheus.URL,
	}, client, time.Now, nil)
	got, err := reader.Bindings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["session-a"] != (Binding{Pod: podA, Location: here, Owner: "ara@example.com"}) ||
		got["session-b"] != (Binding{Pod: podA, Location: other}) {
		t.Fatalf("bindings = %+v, want only the two pods attested by the protected exporter in their exact locations", got)
	}
}

func TestReadKeepsSameNamedPodsInDifferentLocationsSeparate(t *testing.T) {
	var calls atomic.Int32
	at := func(project, cluster, namespace string) map[string]string {
		return map[string]string{"project_id": project, "cluster_name": cluster, "namespace_name": namespace, "pod_name": podA}
	}
	prometheus := fakePrometheus(t, map[string][]map[string]any{
		"cpu_core_usage_time": {
			sample(at("example-project", "example-cluster", "example-sessions"), "0.5"),
			sample(at("example-project", "other-cluster", "other-sessions"), "0.25"),
			sample(at("example-project", "example-cluster", "other-sessions"), "10"),
			sample(at("another-project", "example-cluster", "example-sessions"), "99"),
		},
	}, &calls)
	defer prometheus.Close()
	locations := []Location{exampleLocations[0], {Cluster: "other-cluster", Namespace: "other-sessions"}}
	reader := New(t.Context(), Config{Project: "example-project", Locations: locations, MonitoringAPI: prometheus.URL}, prometheus.Client(), time.Now, nil)
	readings, err := reader.Read(t.Context(), []Session{
		boundSession("session-a", podA),
		{ID: "session-b", Binding: Binding{Pod: podA, Location: locations[1]}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := readings[0], readings[1]; a.CPUCores == nil || *a.CPUCores != 0.5 || b.CPUCores == nil || *b.CPUCores != 0.25 {
		t.Fatalf("readings = %+v, want 0.5 and 0.25 cores from each bound location", readings)
	}
}

// A Reader whose Config names no Location reads no pod and asks Monitoring nothing.
func TestAReaderWithNoLocationsReadsNoPod(t *testing.T) {
	var calls atomic.Int32
	prometheus := fakePrometheus(t, map[string][]map[string]any{}, &calls)
	defer prometheus.Close()
	reader := New(context.Background(), Config{Project: "example-project", MonitoringAPI: prometheus.URL}, prometheus.Client(), time.Now, nil)
	if _, err := reader.Bindings(t.Context()); !errors.Is(err, ErrNoLocations) {
		t.Fatalf("bindings = %v, want ErrNoLocations", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("series queries = %d, want none", got)
	}
}

// Refusals names each field a query cannot hold, so the boot can name each setting.
func TestRefusalsNameEachFieldAQueryCannotHold(t *testing.T) {
	for _, row := range []struct {
		config Config
		want   map[string]string
	}{
		{Config{}, map[string]string{}},
		{Config{Project: "example-project", Locations: exampleLocations, SpendTable: "a-project.dataset.view", CallsTable: "a-project.dataset.calls",
			Evictions: []string{"logging_googleapis_com:user_x"}, OOMKills: "example_oom", DiskVolume: "work",
			GuestDiskUsed: "logging_googleapis_com:user_used", GuestDiskTotal: "logging_googleapis_com:user_total"}, map[string]string{}},
		{Config{SpendTable: "a-project.dataset.view", DiskVolume: "work", GuestDiskUsed: "example_used", Locations: exampleLocations},
			map[string]string{"SpendTable": "beside the pod view's project", "DiskVolume": "beside the pod view's project",
				"GuestDiskUsed": "beside the pod view's project", "Locations": "beside the pod view's project"}},
		{Config{Project: "example-project", GuestDiskUsed: "example_used", GuestDiskTotal: "example_total"},
			map[string]string{"GuestDiskUsed": "beside the disk volume", "GuestDiskTotal": "beside the disk volume"}},
		{Config{Project: "example-project", DiskVolume: "work", GuestDiskUsed: "used[5m]", GuestDiskTotal: `total{pod_name=~".*"}`},
			map[string]string{"GuestDiskUsed": "not a Prometheus metric name", "GuestDiskTotal": "not a Prometheus metric name"}},
		{Config{Project: "example-project", Locations: []Location{exampleLocations[0], {Cluster: "example-cluster"}}},
			map[string]string{"Locations": "not a cluster/namespace pair of Kubernetes names"}},
		{Config{Project: "example-project", Locations: []Location{{Cluster: `x"}`, Namespace: "example-sessions"}}},
			map[string]string{"Locations": "not a cluster/namespace pair of Kubernetes names"}},
		{Config{Project: "Example"}, map[string]string{"Project": "not a Google Cloud project id"}},
		{Config{Project: "example-project", SpendTable: "a-project.dataset`; drop", CallsTable: "dataset.table"},
			map[string]string{"SpendTable": "not a BigQuery table name", "CallsTable": "not a BigQuery table name"}},
		{Config{Project: "example-project", Evictions: []string{"x{pod=~\".*\"}"}, OOMKills: "kills[1h]", DiskVolume: `work"}`},
			map[string]string{"Evictions": "not a Prometheus metric name", "OOMKills": "not a Prometheus metric name", "DiskVolume": "not a Kubernetes volume name"}},
	} {
		got := map[string]string{}
		for _, refusal := range row.config.Refusals() {
			got[refusal.Field] = refusal.Err.Error()
		}
		if len(got) != len(row.want) {
			t.Errorf("Refusals(%+v) = %v, want fields %v", row.config, got, row.want)
			continue
		}
		for field, says := range row.want {
			if !strings.Contains(got[field], says) {
				t.Errorf("Refusals(%+v)[%s] = %q, want it to say %q", row.config, field, got[field], says)
			}
		}
	}
}
