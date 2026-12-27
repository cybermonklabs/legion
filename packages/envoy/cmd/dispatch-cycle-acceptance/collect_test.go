package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAServerLineIsReadFromItsText: a line of the server's text log, as Cloud Logging keeps it in
// textPayload, gives its time, level, message and each field, a quoted one with its escapes read.
func TestAServerLineIsReadFromItsText(t *testing.T) {
	t.Parallel()
	text := `time=2026-12-23T02:03:20.123Z level=INFO msg="dispatch: index upkeep rebuild" table=public.embeddings index=public.embeddings_cosine_ask_part oid_before=16501 oid_after=17001 outcome=completed readings="{\"free_bytes\":1}" duration=2m20s`
	line, ok := parseServerLine(text)
	if !ok {
		t.Fatalf("parseServerLine(%q) read no line", text)
	}
	want := ServerLine{At: time.Date(2026, 12, 23, 2, 3, 20, 123_000_000, time.UTC), Level: "INFO", Message: "dispatch: index upkeep rebuild",
		Fields: map[string]string{"table": "public.embeddings", "index": "public.embeddings_cosine_ask_part", "oid_before": "16501",
			"oid_after": "17001", "outcome": "completed", "readings": `{"free_bytes":1}`, "duration": "2m20s"}}
	if !line.At.Equal(want.At) || line.Level != want.Level || line.Message != want.Message || fmt.Sprint(line.Fields) != fmt.Sprint(want.Fields) {
		t.Fatalf("parseServerLine = %+v, want %+v", line, want)
	}
	for _, text := range []string{"", "no fields here", `level=INFO msg="no time"`, `{"time":"2026-12-23T02:03:20Z","msg":"json"}`} {
		if _, ok := parseServerLine(text); ok {
			t.Errorf("parseServerLine(%q) read a line", text)
		}
	}
}

// TestAWraparoundVacuumIsReadFromTheInstanceLog: PostgreSQL's log of an automatic vacuum to prevent
// wraparound names its relation, which the check reads without its database, and its elapsed
// seconds, which put its start before the line; an ordinary autovacuum and another database's
// vacuum are none.
func TestAWraparoundVacuumIsReadFromTheInstanceLog(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 22, 15, 11, 0, 0, time.UTC)
	text := "automatic aggressive vacuum to prevent wraparound of table \"dispatch.pg_catalog.pg_authid\": index scans: 0\n" +
		"pages: 0 removed, 1 remain, 1 scanned (100.00% of total)\n" +
		"system usage: CPU: user: 0.00 s, system: 0.00 s, elapsed: 660.00 s"
	vacuum, ok := parseWraparound(at, text, "dispatch")
	if !ok || vacuum.Relation != "pg_catalog.pg_authid" || !vacuum.EndedAt.Equal(at) || !vacuum.StartedAt.Equal(at.Add(-11*time.Minute)) {
		t.Fatalf("parseWraparound = %+v, %t; want pg_catalog.pg_authid from %s to %s", vacuum, ok, at.Add(-11*time.Minute), at)
	}
	for _, other := range []string{
		strings.Replace(text, "automatic aggressive vacuum to prevent wraparound", "automatic vacuum", 1),
		strings.Replace(text, "dispatch.pg_catalog", "broker.pg_catalog", 1),
		"checkpoint complete: wrote 1 buffers",
	} {
		if vacuum, ok := parseWraparound(at, other, "dispatch"); ok {
			t.Errorf("parseWraparound read %+v from %q", vacuum, other)
		}
	}
}

// TestSearchRecordsAreCountedByHour: each record counts once in the hour it began; a failed, a
// timed-out and a meaning-timeout search each count, and a timed-out one that also fell back counts
// once among the bad; each step's times are summed into its hour.
func TestSearchRecordsAreCountedByHour(t *testing.T) {
	t.Parallel()
	hour := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	meaning := "meaning_timeout"
	records := []searchRecord{
		{SearchedAt: hour.Add(time.Minute), Status: "ok"},
		{SearchedAt: hour.Add(2 * time.Minute), Status: "failed"},
		{SearchedAt: hour.Add(3 * time.Minute), Status: "timed_out", FallbackReason: &meaning},
		{SearchedAt: hour.Add(4 * time.Minute), Status: "ok", FallbackReason: &meaning},
		{SearchedAt: hour.Add(61 * time.Minute), Status: "ok"},
	}
	for at := range records {
		records[at].Steps = append(records[at].Steps, struct {
			Name    string `json:"name"`
			US      int64  `json:"us"`
			Outcome string `json:"outcome"`
		}{Name: "statement", US: int64(at+1) * 1000})
	}
	hours := searchHours(records)
	if len(hours) != 2 {
		t.Fatalf("searchHours gave %d hours, want 2: %+v", len(hours), hours)
	}
	first := hours[0]
	if !first.Hour.Equal(hour) || first.Total != 4 || first.Failed != 1 || first.TimedOut != 1 || first.MeaningTimeout != 2 || first.Bad != 3 {
		t.Errorf("the first hour = %+v, want 4 searches, 1 failed, 1 timed out, 2 meaning timeouts and 3 bad", first)
	}
	if step := first.Steps["statement"]; step.Count != 4 || step.MaxUS != 4000 || step.P50US != 2000 {
		t.Errorf("the first hour's statement step = %+v, want 4 of them, max 4000 us, median 2000 us", step)
	}
	if hours[1].Total != 1 || hours[1].Bad != 0 {
		t.Errorf("the second hour = %+v, want one search and none bad", hours[1])
	}
}

// TestTheReleasesComeFromTheServersLog: a release is each revision the server's receipts name, from
// the first of its lines; a migration that failed fails the release of its pod; a give-way and a
// migration's spent wait behind a maintenance backend are its waits.
func TestTheReleasesComeFromTheServersLog(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 2, 40, 0, 0, time.UTC)
	entries := []logEntry{
		{Timestamp: at, Pod: "dispatch-a", Text: `{"msg":"github_native_cost_receipt","revision":"0000000000000000000000000000000000000001","kind":"open"}`},
		{Timestamp: at.Add(time.Hour), Pod: "dispatch-b", Text: `{"msg":"github_native_cost_receipt","revision":"0000000000000000000000000000000000000002","kind":"open"}`},
		{Timestamp: at.Add(time.Hour - time.Minute), Pod: "dispatch-b", Text: `time=2026-12-23T03:39:00Z level=INFO msg="dispatch: index upkeep gave way" pid=4100 backend_start=2026-12-23T02:12:50Z application=dispatch-maintenance:cleanup statement=cleanup table=public.embeddings to="migration 20261223033900_x" lock=relation`},
		{Timestamp: at.Add(2 * time.Hour), Pod: "dispatch-c", Text: `time=2026-12-23T04:40:00Z level=ERROR msg="dispatch: migrate database" error="lock timeout"`},
	}
	releases := releasesOf(entries)
	if len(releases) != 3 {
		t.Fatalf("releasesOf gave %d releases, want 3: %+v", len(releases), releases)
	}
	if releases[0].Outcome != "applied" || releases[0].Commit != "0000000000000000000000000000000000000001" || !releases[0].AppliedAt.Equal(at) {
		t.Errorf("the first release = %+v", releases[0])
	}
	second := releases[1]
	if second.Outcome != "applied" || len(second.Waits) != 1 || !second.Waits[0].Maintenance ||
		second.Waits[0].Blocker != "dispatch-maintenance:cleanup" || second.Waits[0].Waiter != "migration 20261223033900_x" {
		t.Errorf("the second release = %+v, want it applied with one wait on dispatch-maintenance:cleanup", second)
	}
	if third := releases[2]; third.Outcome != "failed" {
		t.Errorf("the release whose migration failed = %+v, want failed", third)
	}
}

// TestThePlatformIsMeasuredFromTheServersLines: the rebuild window runs from the first rebuild's
// start to the last rebuild's end, the cycle to the cleanup's end, and the factor and estimate the
// record writes pass the evaluation's platform rule.
func TestThePlatformIsMeasuredFromTheServersLines(t *testing.T) {
	t.Parallel()
	record, err := readRecord(recordPass)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := deriveCycle(record)
	if !ok {
		t.Fatal("the passing record has no cycle")
	}
	rebuilt := rebuildsOf(record, record.Meta.Table, c.Start, *c.End)
	platform, err := measurePlatform(c, rebuilt, record.Platform.Copy, deadline)
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(platform.RebuildWindow) != 11*time.Minute+40*time.Second || time.Duration(platform.Cycle) != 89*time.Minute || platform.Factor != 2 {
		t.Fatalf("measurePlatform = %+v, want a rebuild window of 11m40s, a cycle of 1h29m0s and a factor of 2", platform)
	}
	record.Platform = &platform
	if rules := failedRules(evaluate(record, deadline)); len(rules) > 0 {
		t.Fatalf("the record with the measured platform failed on %v", rules)
	}
}

// TestASeriesIsReadPageByPage: a Cloud Monitoring time series of deltas, over two pages, gives each
// point's interval and value, oldest first.
func TestASeriesIsReadPageByPage(t *testing.T) {
	t.Parallel()
	pages := map[string]string{
		"":       `{"timeSeries":[{"points":[{"interval":{"startTime":"2026-12-22T02:00:00Z","endTime":"2026-12-22T03:00:00Z"},"value":{"int64Value":"650000"}}]}],"nextPageToken":"page-2"}`,
		"page-2": `{"timeSeries":[{"points":[{"interval":{"startTime":"2026-12-22T01:00:00Z","endTime":"2026-12-22T02:00:00Z"},"value":{"int64Value":"640000"}}]}]}`,
	}
	var filters []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		filters = append(filters, r.URL.Query().Get("filter"))
		_, _ = w.Write([]byte(pages[r.URL.Query().Get("pageToken")]))
	}))
	t.Cleanup(server.Close)
	g := google{client: server.Client(), monitoringBase: server.URL, token: func() (string, error) { return "token", nil }}
	points, err := g.deltaSeries(t.Context(), "example-project", `metric.type="cloudsql.googleapis.com/database/postgresql/transaction_id_count"`,
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0].Value != 640000 || points[1].Value != 650000 || !points[0].Start.Before(points[1].Start) {
		t.Fatalf("deltaSeries = %+v, want 640000 then 650000, oldest first", points)
	}
	if len(filters) != 2 || !slices.Contains(filters, filters[0]) || !strings.Contains(filters[0], "transaction_id_count") {
		t.Fatalf("the series was read with the filters %q, want its filter on both pages", filters)
	}
}

// TestLogEntriesAreReadPageByPage: Cloud Logging's entries, over two pages, are read with the
// caller's filter and the span, and each keeps its text, time and pod.
func TestLogEntriesAreReadPageByPage(t *testing.T) {
	t.Parallel()
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if body["pageToken"] == nil {
			_, _ = w.Write([]byte(`{"entries":[{"timestamp":"2026-12-23T02:01:00Z","textPayload":"first","resource":{"labels":{"pod_name":"dispatch-a"}}}],"nextPageToken":"page-2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"entries":[{"timestamp":"2026-12-23T02:02:00Z","textPayload":"second","resource":{"labels":{"pod_name":"dispatch-b"}}}]}`))
	}))
	t.Cleanup(server.Close)
	g := google{client: server.Client(), loggingBase: server.URL, token: func() (string, error) { return "token", nil }}
	from, to := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC), time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	entries, err := g.entries(t.Context(), "example-project", `resource.type="k8s_container"`, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Text != "first" || entries[1].Pod != "dispatch-b" {
		t.Fatalf("entries = %+v", entries)
	}
	filter, _ := bodies[0]["filter"].(string)
	if !strings.Contains(filter, `resource.type="k8s_container"`) || !strings.Contains(filter, "2026-12-23T02:00:00Z") || !strings.Contains(filter, "2026-12-23T03:00:00Z") {
		t.Fatalf("the read's filter %q holds the caller's filter and not the span", filter)
	}
}

// TestCollectRefusesAMissingPrivateName: every private name collect reads is a flag it requires,
// with no default.
func TestCollectRefusesAMissingPrivateName(t *testing.T) {
	t.Parallel()
	full := collectOptions{output: "/tmp/record", deadline: 20 * time.Hour, project: "example-project", instance: "example-instance",
		logFilter: `resource.type="k8s_container"`, instanceLogFilter: `resource.type="cloudsql_database"`, apiURL: "https://dispatch.internal.example",
		apiTokenFile: "/tmp/token", copyRun: "/tmp/copy.json", release: "0000000000000000000000000000000000000001", deployAt: "2026-12-22T00:30:00Z",
		table: "public.embeddings", database: "dispatch", dispatchLogin: "dispatch", watchInterval: 12 * time.Second, poll: time.Minute}
	if err := full.validate(); err != nil {
		t.Fatalf("a complete set of flags was refused: %v", err)
	}
	for name, clear := range map[string]func(*collectOptions){
		"--project":             func(o *collectOptions) { o.project = "" },
		"--instance":            func(o *collectOptions) { o.instance = "" },
		"--log-filter":          func(o *collectOptions) { o.logFilter = "" },
		"--instance-log-filter": func(o *collectOptions) { o.instanceLogFilter = "" },
		"--api-url":             func(o *collectOptions) { o.apiURL = "" },
		"--api-token-file":      func(o *collectOptions) { o.apiTokenFile = "" },
		"--copy-run":            func(o *collectOptions) { o.copyRun = "" },
		"--deploy-at":           func(o *collectOptions) { o.deployAt = "" },
		"--release":             func(o *collectOptions) { o.release = "" },
		"--deadline":            func(o *collectOptions) { o.deadline = 0 },
	} {
		o := full
		clear(&o)
		if err := o.validate(); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s, validate answered %v", name, err)
		}
	}
}
