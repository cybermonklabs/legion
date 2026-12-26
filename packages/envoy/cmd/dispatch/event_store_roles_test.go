package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func TestAPIOnlyBootReadsTheEventStoreWithoutSchemaCredentials(t *testing.T) {
	t.Parallel()
	project := uniqueProjectKey(t, "READ")
	leadTime := fmt.Sprintf(`{"project":%q,"period":"window","period_start":"2026-12-01","merged":2,"p50_minutes":30.5,"p90_minutes":41.25,"max_minutes":44}`, project)
	ciRun := fmt.Sprintf(`{"project":%q,"repository":"acme/widgets","workflow":"checks","event":"pull_request","period":"window","period_start":"2026-12-01","runs":3,"success":2,"failure":1,"cancelled":0,"success_rate":0.6666666666666666,"p50_minutes":12.5,"p90_minutes":20.1}`, project)
	type request struct {
		method, statement, user, password string
	}
	var mu sync.Mutex
	var requests []request
	clickHouse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cannot read statement", http.StatusBadRequest)
			return
		}
		statement := string(body)
		mu.Lock()
		requests = append(requests, request{r.Method, statement, r.Header.Get("X-ClickHouse-User"), r.Header.Get("X-ClickHouse-Key")})
		mu.Unlock()
		if r.Method != http.MethodPost || r.Header.Get("X-ClickHouse-User") != "dispatch_reader" || r.Header.Get("X-ClickHouse-Key") != "<example-read-password>" || !strings.HasPrefix(statement, "SELECT ") || !strings.HasSuffix(statement, "\nFORMAT JSONEachRow") {
			http.Error(w, "only the read login's SELECT is admitted", http.StatusForbidden)
			return
		}
		switch {
		case strings.Contains(statement, "FROM events.project_lead_times("):
			_, _ = io.WriteString(w, leadTime+"\n")
		case strings.Contains(statement, "FROM events.project_ci_runs("):
			_, _ = io.WriteString(w, ciRun+"\n")
		default:
			http.Error(w, "unexpected view", http.StatusBadRequest)
		}
	}))
	t.Cleanup(clickHouse.Close)
	process := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_ROLES":                    "api",
		"DISPATCH_CLICKHOUSE_URL":           clickHouse.URL,
		"DISPATCH_CLICKHOUSE_READ_USER":     "dispatch_reader",
		"DISPATCH_CLICKHOUSE_READ_PASSWORD": "<example-read-password>",
	}})
	process.waitHealthy(t)
	process.createProject(t, project, "Event-store reads")
	path := "/api/v2/projects/" + project + "/delivery"
	body := process.call(t, http.MethodGet, path+"?from=2026-12-01T00:00:00Z&to=2026-12-08T00:00:00Z", "", http.StatusOK)
	var answer struct {
		Project   string `json:"project"`
		Telemetry struct {
			State string  `json:"state"`
			Note  *string `json:"note"`
		} `json:"telemetry"`
		LeadTimes []telemetry.LeadTime `json:"lead_times"`
		CIRuns    []telemetry.CIRun    `json:"ci_runs"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode delivery: %v: %s", err, body)
	}
	if answer.Project != project || answer.Telemetry.State != "configured" || answer.Telemetry.Note != nil {
		t.Fatalf("delivery did not read the configured store: %s", body)
	}
	var wantLeadTimes []telemetry.LeadTime
	var wantCIRuns []telemetry.CIRun
	if err := json.Unmarshal([]byte("["+leadTime+"]"), &wantLeadTimes); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte("["+ciRun+"]"), &wantCIRuns); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(answer.LeadTimes, wantLeadTimes) || !reflect.DeepEqual(answer.CIRuns, wantCIRuns) {
		t.Fatalf("delivery changed the store's rows: %s", body)
	}
	mu.Lock()
	before := len(requests)
	mu.Unlock()
	refused := process.call(t, http.MethodGet, path+"?from=yesterday", "", http.StatusBadRequest)
	if !strings.Contains(string(refused), "INVALID_QUERY") {
		t.Errorf("invalid telemetry window: %s", refused)
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	mu.Lock()
	defer mu.Unlock()
	if before != 2 || len(requests) != before {
		t.Fatalf("ClickHouse requests before/after the invalid window and shutdown = %d/%d, want the two view reads alone: %+v", before, len(requests), requests)
	}
	var views []string
	for _, sent := range requests {
		if sent.method != http.MethodPost || sent.user != "dispatch_reader" || sent.password != "<example-read-password>" || !strings.HasPrefix(sent.statement, "SELECT ") {
			t.Errorf("API-only process sent a request outside the read login: %+v", sent)
		}
		for _, forbidden := range []string{"CREATE ", "ALTER ", "INSERT ", "legion_schema_versions", "project_visibility"} {
			if strings.Contains(sent.statement, forbidden) {
				t.Errorf("API-only process sent schema or snapshot work: %s", sent.statement)
			}
		}
		if !strings.Contains(sent.statement, "project = '"+project+"'") || !strings.Contains(sent.statement, "since = '2026-12-01 00:00:00.000'") || !strings.Contains(sent.statement, "until = '2026-12-08 00:00:00.000'") {
			t.Errorf("view read lost its project or window: %s", sent.statement)
		}
		for _, view := range []string{"events.project_lead_times", "events.project_ci_runs"} {
			if strings.Contains(sent.statement, "FROM "+view+"(") {
				views = append(views, view)
			}
		}
	}
	slices.Sort(views)
	if !slices.Equal(views, []string{"events.project_ci_runs", "events.project_lead_times"}) {
		t.Errorf("API-only process read views %v, want both delivery views", views)
	}
}

func TestMigrateAcceptsRoleScopedClickHouseSettingsWithoutCallingTheStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var calls atomic.Int64
	clickHouse := releaseNetworkRecorder(t, &calls, false)
	for _, row := range []struct {
		name string
		env  map[string]string
	}{
		{"api", map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_CLICKHOUSE_READ_USER": "dispatch_reader", "DISPATCH_CLICKHOUSE_READ_PASSWORD": "<example-read-password>"}},
		{"worker", map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "<example-schema-password>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := migrateEnv(t, database.Pool.Config().ConnString())
			maps.Copy(env, row.env)
			env["DISPATCH_CLICKHOUSE_URL"] = clickHouse.URL
			releaseResult(t, env, 0, "", "migrate")
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("migrate made %d ClickHouse connections, want none", n)
	}
}
