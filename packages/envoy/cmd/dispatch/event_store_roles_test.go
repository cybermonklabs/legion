package main

import (
	"context"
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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/logtest"
)

// Control: a start that does not ask for an address begins the job in the first row.
func TestAWorkerStartsTheEventStoresJobOnlyWithAStoreAddress(t *testing.T) {
	t.Parallel()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for _, tc := range []struct {
		name, url string
		want      []string
	}{
		{"no address", "", nil},
		{"an address", "http://clickhouse.example.test", []string{jobs[jobEventStoreMigrations].name}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &startupState{
				ctx: stopped, runner: jobRunner{roles: workerRole}, database: &store.Store{},
				boot: bootConfig{ClickHouse: telemetry.Config{URL: tc.url}},
			}
			state.startEventStoreMigrations()
			if !slices.Equal(state.runner.started, tc.want) {
				t.Fatalf("the worker started %q, want %q", state.runner.started, tc.want)
			}
		})
	}
}

//nolint:paralleltest // it reads the start's line through the process's default logger.
func TestAWorkerSaysWhetherItMigratesTheEventStore(t *testing.T) {
	for _, row := range []struct {
		name         string
		projectsOnly bool
		want         string
	}{
		{"the migrations", false, "dispatch: starting the event store migrations"},
		{"the list alone", true, "dispatch: keeping the event store's list of projects; this process applies no migration of the store"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			stopped, stop := context.WithCancel(t.Context())
			stop()
			state := &startupState{
				ctx: stopped, runner: jobRunner{roles: workerRole}, database: &store.Store{},
				boot: bootConfig{ClickHouse: telemetry.Config{URL: "http://clickhouse.example.test", ProjectsOnly: row.projectsOnly}},
			}
			state.startEventStoreMigrations()
			var got []string
			for _, record := range logged.Records() {
				got = append(got, record.Message)
			}
			if !slices.Equal(got, []string{row.want}) {
				t.Errorf("the worker logged %q, want %q", got, row.want)
			}
		})
	}
}

func TestAPIOnlyBootReadsTheEventStoreWithoutSchemaCredentials(t *testing.T) {
	t.Parallel()
	project := uniqueProjectKey(t, "READ")
	stageStat := fmt.Sprintf(`{"project":%q,"issue_type":"bug","kind":"stage","segment":"implementer","ended":2,"p50_minutes":45,"p90_minutes":57,"hours":1.5,"share":0.17647058823529413}`, project)
	typeSummary := fmt.Sprintf(`{"project":%q,"issue_type":"bug","finished":3,"finished_last_7_days":3,"p50_hours_to_finish":2,"p90_hours_to_finish":35.599999999999994,"open_visits":1,"oldest_open_visit_minutes":90.5,"open_visit_minutes":[90.5],"largest_segment":"wait handover","largest_share":0.47058823529411764}`, project)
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
		case strings.Contains(statement, "FROM events.stage_stats("):
			_, _ = io.WriteString(w, stageStat+"\n")
		case strings.Contains(statement, "FROM events.issue_type_summaries("):
			_, _ = io.WriteString(w, typeSummary+"\n")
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
	path := "/api/v2/projects/" + project + "/legion/board"
	refused := process.call(t, http.MethodGet, path, "", http.StatusNotFound)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(refused, &refusal); err != nil {
		t.Fatalf("decode the board refusal: %v: %s", err, refused)
	}
	if refusal.Code != "LEGION_NOT_CONFIGURED" {
		t.Fatalf("board without a daemon: %s, want LEGION_NOT_CONFIGURED", refused)
	}
	mu.Lock()
	beforeDaemon := len(requests)
	mu.Unlock()
	if beforeDaemon != 0 {
		t.Fatalf("ClickHouse requests before configuring the daemon = %d, want none", beforeDaemon)
	}
	process.call(t, http.MethodPut, "/api/v2/projects/"+project+"/legion/daemon", `{"state_url":"http://daemon.example.test"}`, http.StatusOK)
	body := process.call(t, http.MethodGet, path, "", http.StatusOK)
	var answer struct {
		Project    string    `json:"project"`
		ComputedAt time.Time `json:"computed_at"`
		Telemetry  struct {
			State  string  `json:"state"`
			Note   *string `json:"note"`
			Window struct {
				From time.Time `json:"from"`
				To   time.Time `json:"to"`
			} `json:"window"`
			Segments      []telemetry.IssueSegment `json:"segments"`
			Stages        []telemetry.IssueStage   `json:"stages"`
			StageStats    []telemetry.StageStat    `json:"stage_stats"`
			TypeSummaries []telemetry.TypeSummary  `json:"type_summaries"`
		} `json:"telemetry"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode board: %v: %s", err, body)
	}
	if answer.Project != project || answer.Telemetry.State != "configured" || answer.Telemetry.Note != nil {
		t.Fatalf("board did not read the configured store: %s", body)
	}
	window := answer.Telemetry.Window
	if answer.ComputedAt.IsZero() || !window.To.Equal(answer.ComputedAt) || !window.From.Equal(answer.ComputedAt.AddDate(0, 0, -7)) {
		t.Errorf("board window %+v, want the seven days up to computed_at %s", window, answer.ComputedAt)
	}
	wantStageStats := []telemetry.StageStat{{
		Project: project, IssueType: "bug", Kind: "stage", Segment: "implementer", Ended: 2,
		P50Minutes: new(45.0), P90Minutes: new(57.0), Hours: new(1.5), Share: new(0.17647058823529413),
	}}
	wantTypeSummaries := []telemetry.TypeSummary{{
		Project: project, IssueType: "bug", Finished: 3, FinishedLast7Days: 3,
		P50HoursToFinish: new(2.0), P90HoursToFinish: new(35.599999999999994), OpenVisits: 1,
		OldestOpenVisitMinutes: new(90.5), OpenVisitMinutes: []float64{90.5},
		LargestSegment: new("wait handover"), LargestShare: new(0.47058823529411764),
	}}
	if !reflect.DeepEqual(answer.Telemetry.StageStats, wantStageStats) || !reflect.DeepEqual(answer.Telemetry.TypeSummaries, wantTypeSummaries) {
		t.Fatalf("board changed the store's rows: %s", body)
	}
	if answer.Telemetry.Segments == nil || len(answer.Telemetry.Segments) != 0 || answer.Telemetry.Stages == nil || len(answer.Telemetry.Stages) != 0 {
		t.Errorf("board without cards has per-issue telemetry, want empty lists: %s", body)
	}
	mu.Lock()
	before := len(requests)
	mu.Unlock()
	refused = process.call(t, http.MethodGet, "/api/v2/projects/bad-key/legion/board", "", http.StatusBadRequest)
	if err := json.Unmarshal(refused, &refusal); err != nil {
		t.Fatalf("decode the invalid project's refusal: %v: %s", err, refused)
	}
	if refusal.Code != "INVALID_PROJECT" {
		t.Errorf("board with an invalid project: %s, want INVALID_PROJECT", refused)
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	mu.Lock()
	defer mu.Unlock()
	if before != 2 || len(requests) != before {
		t.Fatalf("ClickHouse requests before/after the invalid project and shutdown = %d/%d, want the two board view reads alone: %+v", before, len(requests), requests)
	}
	parameters := fmt.Sprintf("issues = '%s-%%', since = '%s', until = '%s')", project,
		window.From.UTC().Format("2006-01-02 15:04:05.000"), window.To.UTC().Format("2006-01-02 15:04:05.000"))
	var views []string
	for _, sent := range requests {
		if sent.method != http.MethodPost || sent.user != "dispatch_reader" || sent.password != "<example-read-password>" || !strings.HasPrefix(sent.statement, "SELECT ") || !strings.HasSuffix(sent.statement, "\nFORMAT JSONEachRow") {
			t.Errorf("API-only process sent a request outside the read login: %+v", sent)
		}
		for _, forbidden := range []string{"CREATE ", "ALTER ", "INSERT ", "legion_schema_versions", "project_visibility"} {
			if strings.Contains(sent.statement, forbidden) {
				t.Errorf("API-only process sent schema or snapshot work: %s", sent.statement)
			}
		}
		_, visible, filtered := strings.Cut(sent.statement, "\nWHERE project = '"+project+"' AND has(CAST([")
		visible, _, bounded := strings.Cut(visible, "] AS Array(String)), project)")
		if !filtered || !bounded || !strings.Contains(sent.statement, parameters) || !strings.Contains(visible, "'"+project+"'") {
			t.Errorf("view read lost its project, viewer filter or board window: %s", sent.statement)
		}
		for _, view := range []string{"events.stage_stats", "events.issue_type_summaries"} {
			if strings.Contains(sent.statement, "FROM "+view+"(") {
				views = append(views, view)
			}
		}
	}
	slices.Sort(views)
	if !slices.Equal(views, []string{"events.issue_type_summaries", "events.stage_stats"}) {
		t.Errorf("API-only process read views %v, want both board window views", views)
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
