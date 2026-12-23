package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// fakeTelemetryStore stands in for ClickHouse's HTTP interface: it answers each statement the
// reader sends with the rows answer gives it, in JSONEachRow, or refuses it as ClickHouse refuses
// a statement, and keeps every statement it was sent.
type fakeTelemetryStore struct {
	mu         sync.Mutex
	statements []string
}

// newFakeTelemetryStore is a reader of a fake store whose answer to a statement is answer's: the
// rows, one JSON object a line, or false for a refusal.
func newFakeTelemetryStore(t *testing.T, answer func(statement string) (string, bool)) (*telemetry.Reader, *fakeTelemetryStore) {
	t.Helper()
	store := &fakeTelemetryStore{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		statement := string(body)
		store.mu.Lock()
		store.statements = append(store.statements, statement)
		store.mu.Unlock()
		rows, ok := answer(statement)
		if !ok {
			w.Header().Set("X-ClickHouse-Exception-Code", "241")
			http.Error(w, "Code: 241. DB::Exception: Memory limit exceeded", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, rows)
	}))
	testcleanup.Add(t, server.Close)
	reader := telemetry.NewReader(telemetry.Config{URL: server.URL, Read: telemetry.Login{User: "dispatch_reader"}})
	if reader == nil {
		t.Fatal("a configuration with a URL and a read user makes no reader")
	}
	return reader, store
}

// sent is every statement the store was sent that reads view.
func (store *fakeTelemetryStore) sent(view string) []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	var statements []string
	for _, statement := range store.statements {
		if strings.Contains(statement, view+"(") {
			statements = append(statements, statement)
		}
	}
	return statements
}

// jsonLines is rows as JSONEachRow writes them, one object a line.
func jsonLines(rows ...string) string { return strings.Join(rows, "\n") + "\n" }

// The rows the fake store answers: two of events.project_lead_times, four of
// events.project_ci_runs (a day and the whole window of two workflows), and
// events.project_ci_jobs over the seven days and over the last 24 hours.
var (
	fakeLeadTimes = jsonLines(
		`{"project":"BRK","period":"day","period_start":"2026-12-07","merged":2,"p50_minutes":30.5,"p90_minutes":41.25,"max_minutes":44}`,
		`{"project":"BRK","period":"window","period_start":"2026-12-01","merged":2,"p50_minutes":30.5,"p90_minutes":41.25,"max_minutes":44}`,
	)
	fakeCIRuns = jsonLines(
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","event":"pull_request","period":"day","period_start":"2026-12-07","runs":3,"success":2,"failure":1,"cancelled":0,"success_rate":0.6666666666666666,"p50_minutes":12.5,"p90_minutes":20.1}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","event":"pull_request","period":"window","period_start":"2026-12-01","runs":3,"success":2,"failure":1,"cancelled":0,"success_rate":0.6666666666666666,"p50_minutes":12.5,"p90_minutes":20.1}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"deploy","event":"push","period":"day","period_start":"2026-12-06","runs":1,"success":0,"failure":0,"cancelled":1,"success_rate":null,"p50_minutes":null,"p90_minutes":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"deploy","event":"push","period":"window","period_start":"2026-12-01","runs":1,"success":0,"failure":0,"cancelled":1,"success_rate":null,"p50_minutes":null,"p90_minutes":null}`,
	)
	fakeWeekJobs = jsonLines(
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"build","results":9,"success":9,"failure":0,"cancelled":0,"p50_minutes":7,"p90_minutes":9,"last_failed_at":null,"last_failed_run_id":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"docs","results":2,"success":2,"failure":0,"cancelled":0,"p50_minutes":1,"p90_minutes":1,"last_failed_at":null,"last_failed_run_id":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"e2e","results":9,"success":7,"failure":2,"cancelled":0,"p50_minutes":31.5,"p90_minutes":40,"last_failed_at":"2026-12-07 09:00:00.000","last_failed_run_id":501}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"lint","results":9,"success":9,"failure":0,"cancelled":0,"p50_minutes":2,"p90_minutes":3,"last_failed_at":null,"last_failed_run_id":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"skipped","results":4,"success":0,"failure":0,"cancelled":4,"p50_minutes":null,"p90_minutes":null,"last_failed_at":null,"last_failed_run_id":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"types","results":9,"success":9,"failure":0,"cancelled":0,"p50_minutes":4,"p90_minutes":5,"last_failed_at":null,"last_failed_run_id":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"unit","results":9,"success":8,"failure":1,"cancelled":0,"p50_minutes":9.5,"p90_minutes":12,"last_failed_at":"2026-12-06 08:00:00.000","last_failed_run_id":499}`,
	)
	fakeDayJobs = jsonLines(
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"build","results":3,"success":3,"failure":0,"cancelled":0,"p50_minutes":7,"p90_minutes":9,"last_failed_at":null,"last_failed_run_id":null}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"e2e","results":3,"success":2,"failure":1,"cancelled":0,"p50_minutes":31.5,"p90_minutes":40,"last_failed_at":"2026-12-07 09:00:00.000","last_failed_run_id":501}`,
		`{"project":"BRK","repository":"acme/widgets","workflow":"checks","job":"unit","results":3,"success":1,"failure":2,"cancelled":0,"p50_minutes":9.5,"p90_minutes":12,"last_failed_at":"2026-12-07 08:00:00.000","last_failed_run_id":500}`,
	)
)

// fakeTelemetryAnswer answers each project view's statement with its fake rows, the jobs of the
// 24 hours before 2026-12-07T12:00:00Z apart from those of the seven days.
func fakeTelemetryAnswer(statement string) (string, bool) {
	switch {
	case strings.Contains(statement, "events.project_lead_times("):
		return fakeLeadTimes, true
	case strings.Contains(statement, "events.project_ci_runs("):
		return fakeCIRuns, true
	case strings.Contains(statement, "events.project_ci_jobs(") && strings.Contains(statement, "since = '2026-12-06 12:00:00.000'"):
		return fakeDayJobs, true
	case strings.Contains(statement, "events.project_ci_jobs("):
		return fakeWeekJobs, true
	}
	return "", false
}

// servedRows is the rows of a JSON list member of answer, each written again by encoding/json, so
// two rows of one value compare equal whatever the order of their members.
func servedRows(t *testing.T, answer map[string]json.RawMessage, member string) []string {
	t.Helper()
	var rows []any
	if err := json.Unmarshal(answer[member], &rows); err != nil {
		t.Fatalf("decode %s=%s: %v", member, answer[member], err)
	}
	written := make([]string, len(rows))
	for i, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		written[i] = string(encoded)
	}
	return written
}

// telemetryRows is the rows of rows, JSONEachRow, that keep holds (every row for a nil keep), each
// written again as servedRows writes a served row, with its last_failed_at, a stored DateTime64,
// as the API writes a time.
func telemetryRows(t *testing.T, rows string, keep func(row map[string]any) bool) []string {
	t.Helper()
	var written []string
	for line := range strings.Lines(rows) {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if failed, ok := row["last_failed_at"].(string); ok {
			row["last_failed_at"] = strings.Replace(strings.TrimSuffix(failed, ".000"), " ", "T", 1) + "Z"
		}
		if keep != nil && !keep(row) {
			continue
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, string(encoded))
	}
	return written
}

// jobsNamed is the rows of rows, JSONEachRow, of the jobs names names, in names' order, each
// written as telemetryRows writes it.
func jobsNamed(t *testing.T, rows string, names ...string) []string {
	t.Helper()
	picked := make([]string, 0, len(names))
	for _, name := range names {
		picked = append(picked, telemetryRows(t, rows, func(row map[string]any) bool { return row["job"] == name })...)
	}
	return picked
}

// TestAProjectsTelemetryPagesServeTheViewsRowsAsTheyAre: with a telemetry reader, a project's
// Delivery read answers events.project_lead_times' rows and events.project_ci_runs' window rows
// over its window, and its Pipeline read the seven days' runs and lead times, the five jobs with
// the highest p50_minutes and the 24 hours' failing jobs, most failures first: each row as the
// store answered it, every statement of the project alone and of the projects its caller sees. A
// store that refuses a statement answers 200 with telemetry failed, the refusal in its note, and
// no row.
func TestAProjectsTelemetryPagesServeTheViewsRowsAsTheyAre(t *testing.T) {
	t.Parallel()
	reader, store := newFakeTelemetryStore(t, fakeTelemetryAnswer)
	rig := newPrivateProjectRig(t, testServerOptions{telemetry: reader})

	window := url.Values{"from": {"2026-12-01T00:00:00Z"}, "to": {"2026-12-08T00:00:00Z"}}
	delivery := readProjectTelemetryPage(t, rig, brokerTestPerson, brokerTestProject, "delivery", window)
	if delivery.Code != http.StatusOK {
		t.Fatalf("delivery: status=%d body=%s", delivery.Code, delivery.Body.String())
	}
	answer := decodeBody[map[string]json.RawMessage](t, delivery)
	if got := string(answer["telemetry"]); got != `{"state":"configured","note":null}` {
		t.Errorf("delivery telemetry=%s, want configured with no note", got)
	}
	if got, want := servedRows(t, answer, "lead_times"), telemetryRows(t, fakeLeadTimes, nil); !slices.Equal(got, want) {
		t.Errorf("delivery lead_times=%v, want the store's rows %v", got, want)
	}
	windowRows := func(row map[string]any) bool { return row["period"] == "window" }
	if got, want := servedRows(t, answer, "ci_runs"), telemetryRows(t, fakeCIRuns, windowRows); !slices.Equal(got, want) {
		t.Errorf("delivery ci_runs=%v, want the store's window rows %v", got, want)
	}
	for _, view := range []string{"events.project_lead_times", "events.project_ci_runs"} {
		statements := store.sent(view)
		if len(statements) != 1 || !strings.Contains(statements[0], "since = '2026-12-01 00:00:00.000', until = '2026-12-08 00:00:00.000'") ||
			!strings.Contains(statements[0], "project = 'BRK' AND has(") || !strings.Contains(statements[0], "'BRK'") {
			t.Errorf("delivery sent %s %q, want one statement of BRK over the window, filtered by the caller's projects", view, statements)
		}
	}

	pipeline := readProjectTelemetryPage(t, rig, brokerTestPerson, brokerTestProject, "pipeline", url.Values{"at": {"2026-12-07T12:00:00Z"}})
	if pipeline.Code != http.StatusOK {
		t.Fatalf("pipeline: status=%d body=%s", pipeline.Code, pipeline.Body.String())
	}
	answer = decodeBody[map[string]json.RawMessage](t, pipeline)
	if got := string(answer["telemetry"]); got != `{"state":"configured","note":null}` {
		t.Errorf("pipeline telemetry=%s, want configured with no note", got)
	}
	for member, want := range map[string][]string{
		"ci_runs":      telemetryRows(t, fakeCIRuns, nil),
		"lead_times":   telemetryRows(t, fakeLeadTimes, nil),
		"slowest_jobs": jobsNamed(t, fakeWeekJobs, "e2e", "unit", "build", "types", "lint"),
		"failing_jobs": jobsNamed(t, fakeDayJobs, "unit", "e2e"),
	} {
		if got := servedRows(t, answer, member); !slices.Equal(got, want) {
			t.Errorf("pipeline %s=%v, want %v", member, got, want)
		}
	}
	jobs := store.sent("events.project_ci_jobs")
	if len(jobs) != 2 || !slices.ContainsFunc(jobs, func(statement string) bool {
		return strings.Contains(statement, "since = '2026-12-01 00:00:00.000', until = '2026-12-08 00:00:00.000'")
	}) || !slices.ContainsFunc(jobs, func(statement string) bool {
		return strings.Contains(statement, "since = '2026-12-06 12:00:00.000', until = '2026-12-07 12:00:00.000'")
	}) {
		t.Errorf("pipeline sent events.project_ci_jobs %q, want one over the seven days and one over the 24 hours before at", jobs)
	}

	refusing, _ := newFakeTelemetryStore(t, func(string) (string, bool) { return "", false })
	refused := newPrivateProjectRig(t, testServerOptions{telemetry: refusing})
	for _, page := range []string{"delivery", "pipeline"} {
		response := readProjectTelemetryPage(t, refused, brokerTestPerson, brokerTestProject, page, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s on a refusing store: status=%d body=%s, want 200", page, response.Code, response.Body.String())
		}
		answer := decodeBody[projectTelemetryPageAnswer](t, response)
		if answer.Telemetry.State != telemetryFailed || answer.Telemetry.Note == nil ||
			!strings.HasPrefix(*answer.Telemetry.Note, "telemetry read failed: ") || !strings.Contains(*answer.Telemetry.Note, "exception 241") {
			t.Errorf("%s on a refusing store: telemetry=%+v, want failed with the refusal in its note", page, answer.Telemetry)
		}
		members := decodeBody[map[string]json.RawMessage](t, response)
		for _, list := range projectTelemetryPageLists[page] {
			if string(members[list]) != "[]" {
				t.Errorf("%s on a refusing store: %s=%s, want an empty list", page, list, members[list])
			}
		}
	}
}
