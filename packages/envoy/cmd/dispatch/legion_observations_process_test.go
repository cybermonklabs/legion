package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

<<<<<<< ours
// TestLegionObservationsProcess boots this tree's real Dispatch, dispatchd-test (serverTag: the
// production build refuses the end-to-end tests' settings that startDispatchProcessWith gives every
// process), stamped as the image build stamps one with the commit of the files it is built from
// (observationsBuild), and requires it to report that commit on /healthz; it is not an in-process
// handler. It uses startDispatchProcessWith and a
// run-owned storetest.Open database; the process is stopped and reaped before that database is
// dropped. A missing DISPATCH_TEST_DATABASE_URL fails the scenario rather than skipping it. The
// database needs the ordinary Dispatch migration prerequisites, not pg_stat_statements or a
// server-setting change.
//
// The generated OpenAPI documents describe the route's contract. This comment is the run guide.
//
// Generate the OpenAPI entries first, since the scenario validates both generated operations and
// their response schemas against the real HTTP bodies:
//
//	cd packages/envoy
//	go run ./cmd/dispatch openapi
//	DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" \
//	DISPATCH_OBSERVATIONS_EVIDENCE_DIR="${TMPDIR:?}/observation-history-evidence" \
//	DISPATCH_OBSERVATIONS_BASE_BINARY="${OBSERVATIONS_BASE_BINARY:?}" \
//	GOMAXPROCS=2 go test -tags testhooks -p=1 -count=1 -v -run '^TestLegionObservationsProcess$' ./cmd/dispatch
//	go run ./cmd/dispatch openapi --check
//
// DISPATCH_OBSERVATIONS_BASE_BINARY is an optional absolute path to a separately built baseline
// Dispatch that does not serve the observation route. startDispatchProcessWith gives it the
// end-to-end tests' settings too, so build it with -tags testhooks; a baseline from before the tag
// holds no testhooks file and takes them under the DISPATCH_TEST_HOOKS=1 that the harness sets.
// The scenario starts it only after stopping
// the new server and requires both aliases to fail the observation-page contract: the baseline
// answers 404 NOT_FOUND at /api/v1 and 404 NO_ROUTE at /api/v2. Without it the log says the
// control was not requested. DISPATCH_OBSERVATIONS_EVIDENCE_DIR must be an absolute directory
// under TMPDIR. The scenario creates and prints a unique child directory there, keeping the full
// HTTP bodies without credential headers, seed inputs, rejected expected populations, generated
// operations, process logs and SQL plans. Without that variable it uses a test-owned temporary
// directory, removed at teardown.
//
// The population is independent of the reader: insertion order supplies the expected tie order,
// and selection is computed from those original inputs rather than from another query of the
// production table. It holds two projects with history, a third without, 1005 rows tied at the
// primary lower bound, rows around each window boundary, raw JSON values, project-level rows, and
// issue keys absent from the issues table. Both aliases read every page and compare every item,
// total, limit and offset with that population. The /api/v2 primary-window read must return a
// nonempty ETag; repeating it with If-None-Match must return 304 with the same tag and no body,
// recorded in v2-conditional-read.json. The scenario also covers exact filters, separate and
// overlapping unions, submicrosecond bounds, empty windows, invalid queries and paging,
// authentication, history retained after the daemon setting is removed, and a restart that finds a
// late insert before a prior offset. Deliberately wrong expected populations delete a tied
// boundary row, replace a null with zero, or add a foreign row; each must fail comparison for its
// own reason. A scratch observations/next schema must reject the actual items response.
//
// The SQL evidence runs EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) on api.LegionObservationsPageQuery
// and api.LegionObservationsCountQuery, the constants the handler uses, on the scenario's own
// database: the first page, a later offset, the count, and the comparison-window page and count,
// with arguments and full plans in sql-*.json. Forty thousand older observations make the recent
// windows selective. The assertions require project/time index conditions, bounded observation
// reads, SQL pagination and the expected returned-row counts, under the database's default planner
// settings. An unbounded scratch query without project/time predicates or pagination must fail
// those assertions.
||||||| base
// TestLegionObservationsProcess boots this tree's real Dispatch, stamped as the image build stamps
// one with the commit of the files it is built from (observationsBuild), and requires it to report
// that commit on /healthz; it is not an in-process handler. It uses startDispatchProcessWith and a
// run-owned storetest.Open database; the process is stopped and reaped before that database is
// dropped. A missing DISPATCH_TEST_DATABASE_URL fails the scenario rather than skipping it. The
// database needs the ordinary Dispatch migration prerequisites, not pg_stat_statements or a
// server-setting change.
//
// The generated OpenAPI documents describe the route's contract. This comment is the run guide.
//
// Generate the OpenAPI entries first, since the scenario validates both generated operations and
// their response schemas against the real HTTP bodies:
//
//	cd packages/envoy
//	go run ./cmd/dispatch openapi
//	DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" \
//	DISPATCH_OBSERVATIONS_EVIDENCE_DIR="${TMPDIR:?}/observation-history-evidence" \
//	DISPATCH_OBSERVATIONS_BASE_BINARY="${OBSERVATIONS_BASE_BINARY:?}" \
//	GOMAXPROCS=2 go test -p=1 -count=1 -v -run '^TestLegionObservationsProcess$' ./cmd/dispatch
//	go run ./cmd/dispatch openapi --check
//
// DISPATCH_OBSERVATIONS_BASE_BINARY is an optional absolute path to a separately built baseline
// Dispatch that does not serve the observation route. The scenario starts it only after stopping
// the new server and requires both aliases to fail the observation-page contract: the baseline
// answers 404 NOT_FOUND at /api/v1 and 404 NO_ROUTE at /api/v2. Without it the log says the
// control was not requested. DISPATCH_OBSERVATIONS_EVIDENCE_DIR must be an absolute directory
// under TMPDIR. The scenario creates and prints a unique child directory there, keeping the full
// HTTP bodies without credential headers, seed inputs, rejected expected populations, generated
// operations, process logs and SQL plans. Without that variable it uses a test-owned temporary
// directory, removed at teardown.
//
// The population is independent of the reader: insertion order supplies the expected tie order,
// and selection is computed from those original inputs rather than from another query of the
// production table. It holds two projects with history, a third without, 1005 rows tied at the
// primary lower bound, rows around each window boundary, raw JSON values, project-level rows, and
// issue keys absent from the issues table. Both aliases read every page and compare every item,
// total, limit and offset with that population. The /api/v2 primary-window read must return a
// nonempty ETag; repeating it with If-None-Match must return 304 with the same tag and no body,
// recorded in v2-conditional-read.json. The scenario also covers exact filters, separate and
// overlapping unions, submicrosecond bounds, empty windows, invalid queries and paging,
// authentication, history retained after the daemon setting is removed, and a restart that finds a
// late insert before a prior offset. Deliberately wrong expected populations delete a tied
// boundary row, replace a null with zero, or add a foreign row; each must fail comparison for its
// own reason. A scratch observations/next schema must reject the actual items response.
//
// The SQL evidence runs EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) on api.LegionObservationsPageQuery
// and api.LegionObservationsCountQuery, the constants the handler uses, on the scenario's own
// database: the first page, a later offset, the count, and the comparison-window page and count,
// with arguments and full plans in sql-*.json. Forty thousand older observations make the recent
// windows selective. The assertions require project/time index conditions, bounded observation
// reads, SQL pagination and the expected returned-row counts, under the database's default planner
// settings. An unbounded scratch query without project/time predicates or pagination must fail
// those assertions.
=======
// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestLegionObservationsProcess(t *testing.T) {
	t.Parallel()
	if strings.TrimSpace(os.Getenv(storetest.DatabaseURLEnv)) == "" {
		t.Fatalf("%s is required; this process scenario must not skip its database proof", storetest.DatabaseURLEnv)
	}
	proof := newObservationHistoryProof(t)
	t.Log("Reproduce HTTP and SQL-plan evidence: DISPATCH_TEST_DATABASE_URL=\"${LEGION_TEST_PG_DSN:?}\" DISPATCH_OBSERVATIONS_EVIDENCE_DIR=\"${TMPDIR:?}/observation-history-evidence\" DISPATCH_OBSERVATIONS_BASE_BINARY=\"${OBSERVATIONS_BASE_BINARY:?}\" GOMAXPROCS=2 go test -tags testhooks -p=1 -count=1 -v -run '^TestLegionObservationsProcess$' ./cmd/dispatch")
	t.Log("Generate contracts first: go run ./cmd/dispatch openapi; check them with: go run ./cmd/dispatch openapi --check")
	database := storetest.Open(t)
	binary, commit := observationsBuild(t)
	dsn := databaseURLOf(t, database)
	process := startDispatchProcessWith(t, dsn, dispatchOptions{Binary: binary})
	process.waitHealthy(t)
	if stamped := defectsServerCommit(t, process); stamped != commit {
		t.Fatalf("the server reports the commit %q on /healthz, want %s, the commit its build is stamped with", stamped, commit)
	}
	proof.request(t, process, "health", "/healthz", asUser(dispatchTestLogin), http.StatusOK, "")
	for _, key := range []string{"HISA", "HISB", "HISE"} {
		process.call(t, http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Observation history"}`, key), http.StatusCreated)
	}
	from := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	population := seedObservationHistory(t, database, from, to)
	proof.keepJSON(t, "population.json", population)
	process.call(t, http.MethodPut, "/api/v1/projects/HISA/legion/daemon", `{"state_url":"http://daemon.example.test"}`, http.StatusOK)

	primary := observationHistoryWindow{from, to}
	separate := observationHistoryWindow{from.Add(-2 * time.Hour), from.Add(-time.Hour)}
	overlap := observationHistoryWindow{from.Add(-time.Microsecond), from.Add(10 * time.Second)}
	east := time.FixedZone("east", 23*60*60+59*60)
	west := time.FixedZone("west", -(23*60*60 + 59*60))
	issue, field, empty, exactIssue, exactField := "HISA-filter", "phase", "", " HISA-raw ", " slot "
	cases := []observationHistoryCase{
		{name: "primary", project: "HISA", windows: []observationHistoryWindow{primary}},
		{name: "foreign-project", project: "HISB", windows: []observationHistoryWindow{primary}},
		{name: "issue-and-field", project: "HISA", windows: []observationHistoryWindow{primary}, issue: &issue, field: &field},
		{name: "issue", project: "HISA", windows: []observationHistoryWindow{primary}, issue: &issue},
		{name: "field", project: "HISA", windows: []observationHistoryWindow{primary}, field: &field},
		{name: "project-level", project: "HISA", windows: []observationHistoryWindow{primary}, issue: &empty},
		{name: "exact-stored-keys", project: "HISA", windows: []observationHistoryWindow{primary}, issue: &exactIssue, field: &exactField},
		{name: "empty-field", project: "HISA", windows: []observationHistoryWindow{primary}, field: &empty},
		{name: "separate-union", project: "HISA", windows: []observationHistoryWindow{primary, separate}},
		{name: "overlapping-union", project: "HISA", windows: []observationHistoryWindow{primary, overlap}},
		{name: "filtered-union", project: "HISA", windows: []observationHistoryWindow{primary, separate}, issue: &issue, field: &field},
		{name: "project-union", project: "HISA", windows: []observationHistoryWindow{primary, separate}, issue: &empty},
		{name: "offset-union", project: "HISA", windows: []observationHistoryWindow{{from.In(east), to.In(west)}, {separate.from.In(west), separate.to.In(east)}}},
		{name: "empty-window", project: "HISA", windows: []observationHistoryWindow{{from, from}}},
		{name: "empty-comparison", project: "HISA", windows: []observationHistoryWindow{primary, {from, from}}},
		{name: "no-history", project: "HISE", windows: []observationHistoryWindow{primary}},
		{name: "submicro-lower", project: "HISA", windows: []observationHistoryWindow{{from.Add(time.Nanosecond), to}}},
		{name: "submicro-upper", project: "HISA", windows: []observationHistoryWindow{{from.Add(-time.Microsecond), from.Add(time.Nanosecond)}}},
		{name: "submicro-both", project: "HISA", windows: []observationHistoryWindow{{from.Add(100 * time.Nanosecond), from.Add(1100 * time.Nanosecond)}}},
		{name: "submicro-comparison", project: "HISA", windows: []observationHistoryWindow{{to, to}, {from.Add(time.Nanosecond), from.Add(1100 * time.Nanosecond)}}},
	}
	var primaryItems []observationHistoryItem
	for _, version := range []string{"v1", "v2"} {
		for _, scenario := range cases {
			items := proof.pages(t, process, version, scenario, population)
			if version == "v1" && scenario.name == "primary" {
				primaryItems = items
			}
		}
		path := "/api/" + version + "/projects/HISA/legion/observations?" + primary.query().Encode()
		proof.request(t, process, version+"-unauthenticated", path, nil, http.StatusUnauthorized, "NO_IDENTITY")
		proof.refusals(t, process, version, primary)
		proof.request(t, process, version+"-invalid-project", strings.Replace(path, "/HISA/", "/bad-key/", 1), asUser(dispatchTestLogin), http.StatusBadRequest, "INVALID_PROJECT")
		proof.request(t, process, version+"-unknown-project", strings.Replace(path, "/HISA/", "/HISZ/", 1), asUser(dispatchTestLogin), http.StatusNotFound, "PROJECT_NOT_FOUND")
		subnano := primary.query()
		subnano.Set("from", "2026-10-01T10:00:00.0000000001Z")
		body := proof.request(t, process, version+"-subnanosecond", "/api/"+version+"/projects/HISA/legion/observations?"+subnano.Encode(), asUser(dispatchTestLogin), http.StatusOK, "")
		want := (observationHistoryCase{project: "HISA", windows: []observationHistoryWindow{{from.Add(time.Nanosecond), to}}}).expected(population)
		if err := compareObservationHistoryPage(body, want, len(want), 1000, 0); err != nil {
			t.Fatalf("subnanosecond lower bound: %v", err)
		}
		equivalent := primary.query()
		equivalent.Set("from", "2026-10-01T10:00:00.0000000001000Z")
		equivalent.Set("to", "2026-10-01T10:00:00.0000000001Z")
		equivalent.Set("compare_from", "2026-10-01T10:00:00.0000000001Z")
		equivalent.Set("compare_to", "2026-10-01T10:00:00.0000000001000Z")
		body = proof.request(t, process, version+"-fractional-equivalence", "/api/"+version+"/projects/HISA/legion/observations?"+equivalent.Encode(), asUser(dispatchTestLogin), http.StatusOK, "")
		if err := compareObservationHistoryPage(body, nil, 0, 1000, 0); err != nil {
			t.Fatalf("equal arbitrary-fraction bounds: %v", err)
		}
	}
	t.Run("v2-conditional-read", func(t *testing.T) {
		path := "/api/v2/projects/HISA/legion/observations?" + primary.query().Encode()
		first := process.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
		tag := first.header.Get("ETag")
		if first.status != http.StatusOK || tag == "" {
			t.Fatalf("GET %s: %s with ETag %q; want 200 with a nonempty ETag", path, first, tag)
		}
		if err := compareObservationHistoryPage(first.body, primaryItems[:1000], len(primaryItems), 1000, 0); err != nil {
			t.Fatalf("conditional read's first page: %v", err)
		}
		header := asUser(dispatchTestLogin)
		header.Set("If-None-Match", tag)
		again := process.send(t, http.MethodGet, path, "", header)
		proof.keepJSON(t, "v2-conditional-read.json", map[string]any{
			"method": http.MethodGet, "path": path,
			"first_status": first.status, "first_etag": tag, "first_body_bytes": len(first.body),
			"if_none_match": header.Get("If-None-Match"), "status": again.status,
			"etag": again.header.Get("ETag"), "body_bytes": len(again.body),
		})
		if again.status != http.StatusNotModified || len(again.body) != 0 || again.header.Get("ETag") != tag {
			t.Fatalf("GET %s with If-None-Match %s: %s with ETag %q and %d body bytes; want 304 with the same tag and no body",
				path, tag, again, again.header.Get("ETag"), len(again.body))
		}
		t.Logf("v2 conditional read: %d ETag %s; If-None-Match returned %d with %d body bytes", first.status, tag, again.status, len(again.body))
	})
	proof.expectationControls(t, primaryItems, population)
	proof.contracts(t)
	proof.plans(t, database, primary, separate, population)

	process.call(t, http.MethodDelete, "/api/v1/projects/HISA/legion/daemon", "", http.StatusNoContent)
	for _, version := range []string{"v1", "v2"} {
		scenario := cases[0]
		scenario.name = "retained-without-daemon"
		proof.pages(t, process, version, scenario, population)
	}
	late := observationHistorySeed{Project: "HISA", observationHistoryItem: observationHistoryItem{
		Issue: "HISA-late", Field: "phase", Value: json.RawMessage(`"late"`), ObservedAt: from.Add(-time.Microsecond),
	}}
	lateCase := observationHistoryCase{name: "before-late-insert", project: "HISA", windows: []observationHistoryWindow{{from.Add(-2 * time.Microsecond), to}}}
	before := lateCase.expected(population)
	query := lateCase.query()
	query.Set("limit", "2")
	body := proof.request(t, process, "late-first-page", "/api/v2/projects/HISA/legion/observations?"+query.Encode(), asUser(dispatchTestLogin), http.StatusOK, "")
	if err := compareObservationHistoryPage(body, before[:2], len(before), 2, 0); err != nil {
		t.Fatal(err)
	}
	insertObservationHistory(t, database, []observationHistorySeed{late})
	population = append(population, late)
	lateCase.name = "restart-finds-late-insert"
	restarted := proof.pages(t, process, "v2", lateCase, population)
	if !slices.ContainsFunc(restarted, func(item observationHistoryItem) bool { return item.Issue == late.Issue }) {
		t.Fatal("restart omitted the late observation")
	}
	process.Terminate(t)
	process.WaitExit(t, "observation history proof")
	proof.keep(t, "server.log", []byte(process.Output.String()))
	if base := os.Getenv("DISPATCH_OBSERVATIONS_BASE_BINARY"); base != "" {
		if !filepath.IsAbs(base) {
			t.Fatal("DISPATCH_OBSERVATIONS_BASE_BINARY must be an absolute path")
		}
		baseline := startDispatchProcessWith(t, dsn, dispatchOptions{Binary: base})
		baseline.waitHealthy(t)
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/projects/HISA/legion/observations?" + primary.query().Encode()
			code := "NOT_FOUND"
			if version == "v2" {
				code = "NO_ROUTE"
			}
			answer := proof.request(t, baseline, version+"-base-absent-route", path, asUser(dispatchTestLogin), http.StatusNotFound, code)
			if err := compareObservationHistoryPage(answer, primaryItems[:1000], len(primaryItems), 1000, 0); err == nil {
				t.Fatal("base absent-route negative control passed the observation page contract")
			} else {
				t.Logf("%s base negative control rejected: %v", version, err)
			}
		}
		baseline.Terminate(t)
		baseline.WaitExit(t, "absent-route negative control")
		proof.keep(t, "base-server.log", []byte(baseline.Output.String()))
	} else {
		t.Log("base-binary negative control not requested; set DISPATCH_OBSERVATIONS_BASE_BINARY to exercise it")
	}
	proof.keepJSON(t, "run.json", map[string]any{"commit": commit, "database": database.Pool.Config().ConnConfig.Database, "items": len(primaryItems), "base_binary_requested": os.Getenv("DISPATCH_OBSERVATIONS_BASE_BINARY") != ""})
	t.Logf("Observation history HTTP, expected population, rejected controls, generated schemas and SQL plans: %s", proof.dir)
}

func observationsBuild(t *testing.T) (string, string) {
	t.Helper()
	binary, declared := declaredCheckoutBuild(t, "envoy-dispatch-observations")
	if !declared {
		commit := defectsCheckoutCommit(t)
		return cmdtest.BuildStamped(t, "envoy-dispatch-observations", commit, serverTag), commit
	}
	path, _ := declaredCheckoutBuild(t, "COMMIT")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the commit the declared build is stamped with: %v", err)
	}
	commit := strings.TrimSuffix(string(body), "\n")
	if !fullCommit.MatchString(commit) {
		t.Fatalf("%s holds %q, not a whole commit id", path, commit)
	}
	return binary, commit
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type observationHistoryItem struct {
	Issue      string          `json:"issue"`
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	ObservedAt time.Time       `json:"observed_at"`
}

type observationHistorySeed struct {
	Project string `json:"project"`
	observationHistoryItem
}

type observationHistoryWindow struct{ from, to time.Time }

func (window observationHistoryWindow) query() url.Values {
	return url.Values{"from": {window.from.Format(time.RFC3339Nano)}, "to": {window.to.Format(time.RFC3339Nano)}}
}

type observationHistoryCase struct {
	name, project string
	windows       []observationHistoryWindow
	issue, field  *string
}

func (scenario observationHistoryCase) query() url.Values {
	query := scenario.windows[0].query()
	if len(scenario.windows) == 2 {
		query.Set("compare_from", scenario.windows[1].from.Format(time.RFC3339Nano))
		query.Set("compare_to", scenario.windows[1].to.Format(time.RFC3339Nano))
	}
	if scenario.issue != nil {
		query.Set("issue", *scenario.issue)
	}
	if scenario.field != nil {
		query.Set("field", *scenario.field)
	}
	return query
}

func (scenario observationHistoryCase) expected(population []observationHistorySeed) []observationHistoryItem {
	items := make([]observationHistoryItem, 0)
	for _, row := range population {
		if row.Project != scenario.project || (scenario.issue != nil && row.Issue != *scenario.issue) || (scenario.field != nil && row.Field != *scenario.field) {
			continue
		}
		for _, window := range scenario.windows {
			if !row.ObservedAt.Before(window.from) && row.ObservedAt.Before(window.to) {
				items = append(items, row.observationHistoryItem)
				break
			}
		}
	}
	slices.SortStableFunc(items, func(a, b observationHistoryItem) int { return a.ObservedAt.Compare(b.ObservedAt) })
	return items
}

func seedObservationHistory(t *testing.T, database *store.Store, from, to time.Time) []observationHistorySeed {
	t.Helper()
	var population []observationHistorySeed
	add := func(project, issue, field, value string, at time.Time) {
		population = append(population, observationHistorySeed{project, observationHistoryItem{issue, field, json.RawMessage(value), at}})
	}
	values := []string{`"working"`, `42`, `null`, `["held",2]`, `{"future":{"known":false}}`, `true`, `123456789012345678901234567890.123456789`}
	for n := range 1005 {
		add("HISA", fmt.Sprintf("HISA-tied-%04d", n), "phase", values[n%len(values)], from)
	}
	add("HISA", "before", "phase", `"before"`, from.Add(-time.Microsecond))
	add("HISA", "", "admission", `{"active":2}`, from.Add(time.Microsecond))
	add("HISA", "GONE-999999", "future.field", `null`, from.Add(2*time.Microsecond))
	add("HISA", " HISA-raw ", " slot ", `false`, from.Add(3*time.Microsecond))
	add("HISA", "HISA-filter", "phase", `"later"`, from.Add(10*time.Second))
	add("HISA", "HISA-filter", "slot", `0`, from.Add(10*time.Second))
	add("HISA", "empty-field", "", `[]`, from.Add(11*time.Second))
	add("HISA", "last", "phase", `"last"`, to.Add(-time.Microsecond))
	add("HISA", "upper", "phase", `"excluded"`, to)
	add("HISA", "after", "phase", `"excluded"`, to.Add(time.Microsecond))
	for _, point := range []struct {
		name string
		at   time.Time
	}{
		{"compare-before", from.Add(-2*time.Hour - time.Microsecond)},
		{"compare-lower", from.Add(-2 * time.Hour)},
		{"compare-last", from.Add(-time.Hour - time.Microsecond)},
		{"compare-upper", from.Add(-time.Hour)},
	} {
		add("HISA", point.name, "phase", `"comparison"`, point.at)
	}
	add("HISA", "HISA-filter", "phase", `"previous"`, from.Add(-90*time.Minute))
	add("HISA", "", "admission", `null`, from.Add(-90*time.Minute))
	add("HISB", "HISA-tied-0000", "phase", `"foreign"`, from)
	add("HISB", "", "admission", `null`, from.Add(time.Microsecond))
	insertObservationHistory(t, database, population)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select project, 'old-' || n, 'phase', 'null'::jsonb, $1::timestamptz
		from (values ('HISA'), ('HISB')) projects(project) cross join generate_series(1,20000) n`, from.Add(-30*24*time.Hour)); err != nil {
		t.Fatalf("seed older observations for selective SQL plans: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), "analyze legion_observations"); err != nil {
		t.Fatal(err)
	}
	return population
}

func insertObservationHistory(t *testing.T, database *store.Store, population []observationHistorySeed) {
	t.Helper()
	rows := make([][]any, 0, len(population))
	for _, row := range population {
		rows = append(rows, []any{row.Project, row.Issue, row.Field, row.Value, row.ObservedAt})
	}
	if count, err := database.Pool.CopyFrom(context.Background(), pgx.Identifier{"legion_observations"}, []string{"project", "issue_key", "field", "value", "observed_at"}, pgx.CopyFromRows(rows)); err != nil || count != int64(len(rows)) {
		t.Fatalf("insert observation population: inserted %d of %d: %v", count, len(rows), err)
	}
}

type observationHistoryProof struct {
	dir     string
	next    int
	primary map[string][]byte
}

func newObservationHistoryProof(t *testing.T) *observationHistoryProof {
	t.Helper()
	dir := t.TempDir()
	if root := os.Getenv("DISPATCH_OBSERVATIONS_EVIDENCE_DIR"); root != "" {
		tmp := os.Getenv("TMPDIR")
		relative, err := filepath.Rel(tmp, root)
		if tmp == "" || !filepath.IsAbs(tmp) || !filepath.IsAbs(root) || err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			t.Fatal("DISPATCH_OBSERVATIONS_EVIDENCE_DIR must be an absolute directory under TMPDIR")
		}
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		dir, err = os.MkdirTemp(root, "observation-history-")
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("Observation history evidence directory: %s", dir)
	return &observationHistoryProof{dir: dir, primary: map[string][]byte{}}
}

func (proof *observationHistoryProof) keep(t *testing.T, name string, body []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(proof.dir, name), body, 0600); err != nil {
		t.Fatal(err)
	}
}

func (proof *observationHistoryProof) keepJSON(t *testing.T, name string, value any) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	proof.keep(t, name, append(body, '\n'))
}

func (proof *observationHistoryProof) request(t *testing.T, process *dispatchProcess, name, path string, headers http.Header, status int, code string) []byte {
	t.Helper()
	answer := process.send(t, http.MethodGet, path, "", headers)
	proof.next++
	proof.keepJSON(t, fmt.Sprintf("http-%03d-%s.json", proof.next, name), map[string]any{
		"method": http.MethodGet, "path": path, "status": answer.status, "body": json.RawMessage(answer.body),
	})
	if answer.status != status || (code != "" && answer.code() != code) {
		t.Fatalf("GET %s: %s; want status %d code %q", path, answer, status, code)
	}
	if status >= 400 {
		var refusal map[string]json.RawMessage
		if err := json.Unmarshal(answer.body, &refusal); err != nil || len(refusal["code"]) == 0 || len(refusal["error"]) == 0 {
			t.Fatalf("GET %s: refusal is not {code,error}: %s", path, answer.body)
		}
	}
	return answer.body
}

func (proof *observationHistoryProof) pages(t *testing.T, process *dispatchProcess, version string, scenario observationHistoryCase, population []observationHistorySeed) []observationHistoryItem {
	t.Helper()
	want := scenario.expected(population)
	query := scenario.query()
	var all []observationHistoryItem
	for offset := 0; ; offset += 1000 {
		query.Set("offset", strconv.Itoa(offset))
		path := "/api/" + version + "/projects/" + scenario.project + "/legion/observations?" + query.Encode()
		body := proof.request(t, process, version+"-"+scenario.name, path, asUser(dispatchTestLogin), http.StatusOK, "")
		end := min(offset+1000, len(want))
		start := min(offset, len(want))
		if err := compareObservationHistoryPage(body, want[start:end], len(want), 1000, offset); err != nil {
			t.Fatalf("%s %s at offset %d: %v", version, scenario.name, offset, err)
		}
		var actual struct {
			Items []observationHistoryItem `json:"items"`
		}
		if err := json.Unmarshal(body, &actual); err != nil {
			t.Fatal(err)
		}
		all = append(all, actual.Items...)
		if scenario.name == "primary" && offset == 0 {
			proof.primary[version] = body
		}
		if offset >= len(want) {
			break
		}
	}
	for _, limit := range []int{1, 1000} {
		query.Set("offset", "0")
		query.Set("limit", strconv.Itoa(limit))
		body := proof.request(t, process, version+"-"+scenario.name+"-explicit-limit", "/api/"+version+"/projects/"+scenario.project+"/legion/observations?"+query.Encode(), asUser(dispatchTestLogin), http.StatusOK, "")
		if err := compareObservationHistoryPage(body, want[:min(limit, len(want))], len(want), limit, 0); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

func compareObservationHistoryPage(body []byte, want []observationHistoryItem, total, limit, offset int) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return err
	}
	if len(envelope) != 4 || envelope["items"] == nil || envelope["total"] == nil || envelope["limit"] == nil || envelope["offset"] == nil {
		return fmt.Errorf("page must contain only items,total,limit,offset; got %s", body)
	}
	var page struct {
		Items  []json.RawMessage `json:"items"`
		Total  int               `json:"total"`
		Limit  int               `json:"limit"`
		Offset int               `json:"offset"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return err
	}
	if page.Items == nil || page.Total != total || page.Limit != limit || page.Offset != offset {
		return fmt.Errorf("envelope items null=%t,total=%d,limit=%d,offset=%d; want nonnull,%d,%d,%d", page.Items == nil, page.Total, page.Limit, page.Offset, total, limit, offset)
	}
	items := make([]observationHistoryItem, 0, len(page.Items))
	for _, raw := range page.Items {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 4 || fields["issue"] == nil || fields["field"] == nil || fields["value"] == nil || fields["observed_at"] == nil {
			return fmt.Errorf("item must contain only issue,field,value,observed_at: %s", raw)
		}
		var item observationHistoryItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		items = append(items, item)
	}
	return compareObservationHistoryItems(items, want)
}

func compareObservationHistoryItems(got, want []observationHistoryItem) error {
	if len(got) != len(want) {
		return fmt.Errorf("item count %d, want %d", len(got), len(want))
	}
	for index := range got {
		a, b := got[index], want[index]
		if a.Issue != b.Issue || a.Field != b.Field || !a.ObservedAt.Equal(b.ObservedAt) {
			return fmt.Errorf("item %d identity/order (%q,%q,%s), want (%q,%q,%s)", index, a.Issue, a.Field, a.ObservedAt, b.Issue, b.Field, b.ObservedAt)
		}
		var av, bv any
		ad, bd := json.NewDecoder(bytes.NewReader(a.Value)), json.NewDecoder(bytes.NewReader(b.Value))
		ad.UseNumber()
		bd.UseNumber()
		if err := ad.Decode(&av); err != nil {
			return err
		}
		if err := bd.Decode(&bv); err != nil {
			return err
		}
		if !reflect.DeepEqual(av, bv) {
			return fmt.Errorf("item %d value %s, want %s", index, a.Value, b.Value)
		}
	}
	return nil
}

func (proof *observationHistoryProof) refusals(t *testing.T, process *dispatchProcess, version string, window observationHistoryWindow) {
	t.Helper()
	queries := []url.Values{{}}
	for _, key := range []string{"from", "to"} {
		for _, value := range []string{"missing", "", "not-a-time", "2026-10-01"} {
			query := window.query()
			if value == "missing" {
				query.Del(key)
			} else {
				query.Set(key, value)
			}
			queries = append(queries, query)
		}
	}
	reversed := window.query()
	reversed.Set("from", window.to.Add(time.Second).Format(time.RFC3339Nano))
	queries = append(queries, reversed)
	for _, key := range []string{"compare_from", "compare_to"} {
		query := window.query()
		query.Set(key, window.from.Format(time.RFC3339Nano))
		queries = append(queries, query)
		for _, value := range []string{"", "not-a-time"} {
			query := window.query()
			query.Set("compare_from", window.from.Format(time.RFC3339Nano))
			query.Set("compare_to", window.to.Format(time.RFC3339Nano))
			query.Set(key, value)
			queries = append(queries, query)
		}
	}
	syntaxWindow := observationHistoryWindow{window.from.Add(-48 * time.Hour), window.to.Add(48 * time.Hour)}
	for _, key := range []string{"from", "to", "compare_from", "compare_to"} {
		for _, value := range []string{
			"2026-10-01T10:00:00,0000001Z",
			"2026-10-01T10:00:00+24:00",
			"2026-10-01T10:00:00+00:60",
			"2026-10-01T10:00:00-24:00",
			"2026-10-01T10:00:00-00:60",
			"2026-10-01T9:00:00Z",
			"2026-10-01T10:00:00.Z",
		} {
			query := syntaxWindow.query()
			query.Set("compare_from", syntaxWindow.from.Format(time.RFC3339Nano))
			query.Set("compare_to", syntaxWindow.to.Format(time.RFC3339Nano))
			query.Set(key, value)
			queries = append(queries, query)
		}
	}
	compareReversed := window.query()
	compareReversed.Set("compare_from", window.to.Format(time.RFC3339Nano))
	compareReversed.Set("compare_to", window.from.Format(time.RFC3339Nano))
	queries = append(queries, compareReversed)
	fineReversed := window.query()
	fineReversed.Set("from", "2026-10-01T10:00:00.0000000002Z")
	fineReversed.Set("to", "2026-10-01T10:00:00.0000000001Z")
	queries = append(queries, fineReversed)
	for _, key := range []string{"from", "to", "compare_from", "compare_to", "issue", "field"} {
		query := window.query()
		query.Set("compare_from", window.from.Format(time.RFC3339Nano))
		query.Set("compare_to", window.to.Format(time.RFC3339Nano))
		query.Set("issue", "")
		query.Set("field", "")
		query.Add(key, "duplicate")
		queries = append(queries, query)
	}
	for _, query := range queries {
		proof.request(t, process, version+"-invalid-window", "/api/"+version+"/projects/HISA/legion/observations?"+query.Encode(), asUser(dispatchTestLogin), http.StatusBadRequest, "INVALID_QUERY")
	}
	for _, malformed := range []string{"&field=%zz", "&field=x;y"} {
		proof.request(t, process, version+"-malformed-encoding", "/api/"+version+"/projects/HISA/legion/observations?"+window.query().Encode()+malformed, asUser(dispatchTestLogin), http.StatusBadRequest, "INVALID_QUERY")
	}
	for _, key := range []string{"limit", "offset"} {
		values := []string{"", "-1", "1.5", "no", "999999999999999999999999999999999999"}
		if key == "limit" {
			values = append(values, "0", "1001")
		}
		duplicate := window.query()
		duplicate[key] = []string{"1", "2"}
		proof.request(t, process, version+"-duplicate-"+key, "/api/"+version+"/projects/HISA/legion/observations?"+duplicate.Encode(), asUser(dispatchTestLogin), http.StatusBadRequest, "INVALID_"+strings.ToUpper(key))
		for _, value := range values {
			query := window.query()
			query.Set(key, value)
			proof.request(t, process, version+"-invalid-"+key, "/api/"+version+"/projects/HISA/legion/observations?"+query.Encode(), asUser(dispatchTestLogin), http.StatusBadRequest, "INVALID_"+strings.ToUpper(key))
		}
	}
}

func (proof *observationHistoryProof) expectationControls(t *testing.T, items []observationHistoryItem, population []observationHistorySeed) {
	t.Helper()
	deleted := slices.Delete(slices.Clone(items), 500, 501)
	zero := slices.Clone(items)
	null := slices.IndexFunc(zero, func(item observationHistoryItem) bool { return string(item.Value) == "null" })
	if null < 0 {
		t.Fatal("control population has no null tombstone")
	}
	zero[null].Value = json.RawMessage("0")
	foreign := slices.Clone(items)
	for _, row := range population {
		if row.Project == "HISB" {
			foreign = append(foreign, row.observationHistoryItem)
			break
		}
	}
	for _, control := range []struct {
		name, reason string
		items        []observationHistoryItem
	}{{"deleted-tied-boundary", "item count", deleted}, {"null-replaced-with-zero", "value", zero}, {"foreign-row-added", "item count", foreign}} {
		err := compareObservationHistoryItems(items, control.items)
		if err == nil || !strings.Contains(err.Error(), control.reason) {
			t.Fatalf("%s control: %v; want rejection for %s", control.name, err, control.reason)
		}
		proof.keepJSON(t, "rejected-"+control.name+".json", map[string]any{"reason": err.Error(), "expected": control.items})
		t.Logf("rejected %s: %v", control.name, err)
	}
}

func (proof *observationHistoryProof) plans(t *testing.T, database *store.Store, primary, comparison observationHistoryWindow, population []observationHistorySeed) {
	t.Helper()
	ctx := context.Background()
	for _, scenario := range []struct {
		name           string
		count, compare bool
		offset         int
	}{{name: "first-page"}, {name: "later-offset", offset: 1000}, {name: "count", count: true}, {name: "comparison-page", compare: true}, {name: "comparison-count", count: true, compare: true}} {
		statement := api.LegionObservationsPageQuery
		if scenario.count {
			statement = api.LegionObservationsCountQuery
		}
		var compareFrom, compareTo any
		windows := []observationHistoryWindow{primary}
		if scenario.compare {
			compareFrom, compareTo = comparison.from, comparison.to
			windows = append(windows, comparison)
		}
		args := []any{"HISA", primary.from, primary.to, nil, nil, compareFrom, compareTo}
		if !scenario.count {
			args = append(args, 1000, scenario.offset)
		}
		var raw []byte
		if err := database.Pool.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement, args...).Scan(&raw); err != nil {
			t.Fatalf("explain actual %s SQL: %v", scenario.name, err)
		}
		proof.keepJSON(t, "sql-"+scenario.name+".json", map[string]any{"sql": statement, "arguments": args, "explain": json.RawMessage(raw)})
		plan := explaintest.OnePlan(t, raw)
		want := (observationHistoryCase{project: "HISA", windows: windows}).expected(population)
		rows := min(1000, max(0, len(want)-scenario.offset))
		if scenario.count {
			rows = 1
		}
		if err := observationHistoryPlanError(t, statement, plan, !scenario.count, rows); err != nil {
			t.Fatalf("%s: %v\n%s", scenario.name, err, raw)
		}
		t.Logf("SQL %s: %.0f returned rows; selective project/time index conditions and SQL pagination verified; %s", scenario.name, explaintest.Nodes(t, plan)[0].Rows, filepath.Join(proof.dir, "sql-"+scenario.name+".json"))
	}
	control := `select issue_key, field, value, observed_at from legion_observations order by observed_at, id`
	var raw []byte
	if err := database.Pool.QueryRow(ctx, "explain (analyze, buffers, format json) "+control).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	err := observationHistoryPlanError(t, control, explaintest.OnePlan(t, raw), true, 1000)
	if err == nil || !strings.Contains(err.Error(), "pagination") || !strings.Contains(err.Error(), "project/time") {
		t.Fatalf("unbounded SQL control rejected for wrong reason: %v", err)
	}
	proof.keepJSON(t, "rejected-unbounded-sql.json", map[string]any{"sql": control, "reason": err.Error(), "explain": json.RawMessage(raw)})
	t.Logf("rejected unbounded SQL: %v", err)
}

func observationHistoryPlanError(t *testing.T, statement string, plan json.RawMessage, paged bool, rows int) error {
	t.Helper()
	var faults []string
	nodes := explaintest.Nodes(t, plan)
	if len(nodes) == 0 || nodes[0].Rows != float64(rows) {
		faults = append(faults, fmt.Sprintf("returned rows differ from %d", rows))
	}
	if paged && (len(nodes) == 0 || nodes[0].Type != "Limit" || !strings.Contains(statement, "limit $") || !strings.Contains(statement, "offset $")) {
		faults = append(faults, "SQL pagination is absent")
	}
	if paged && !strings.Contains(statement, "order by observed_at, id") {
		faults = append(faults, "SQL observation/id ordering is absent")
	}
	keyed := false
	for _, node := range nodes {
		if node.Index == "legion_observations_project_observed_at" && strings.Contains(node.IndexCond, "project") && strings.Contains(node.IndexCond, "observed_at >=") && strings.Contains(node.IndexCond, "observed_at <") {
			keyed = true
		}
	}
	if !keyed {
		faults = append(faults, "selective project/time index conditions are absent")
	}
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation == "legion_observations" && read.RowsRead > 1500 {
			faults = append(faults, fmt.Sprintf("project/time scan reads %.0f rows, want at most 1500", read.RowsRead))
		}
	}
	if len(faults) != 0 {
		return fmt.Errorf("%s", strings.Join(faults, "; "))
	}
	return nil
}

func (proof *observationHistoryProof) contracts(t *testing.T) {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..")
	for _, version := range []string{"v1", "v2"} {
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(proof.primary[version]))
		if err != nil {
			t.Fatalf("decode the real %s first-page response: %v", version, err)
		}
		path := api.OpenAPIDocumentPath
		if version == "v2" {
			path = api.OpenAPIV2DocumentPath
		}
		raw, err := openapifiles.Read(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("read generated %s entries; run the OpenAPI producer before this scenario: %v", version, err)
		}
		read, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		document := read.(map[string]any)
		route := "/api/" + version + "/projects/{key}/legion/observations"
		paths := document["paths"].(map[string]any)
		entry, ok := paths[route].(map[string]any)
		if !ok {
			t.Fatalf("generated %s has no observation route; run the OpenAPI producer", version)
		}
		operation := entry["get"].(map[string]any)
		proof.keepJSON(t, version+"-generated-operation.json", operation)
		parameters := map[string]map[string]any{}
		for _, raw := range operation["parameters"].([]any) {
			parameter := raw.(map[string]any)
			parameters[parameter["name"].(string)] = parameter
		}
		for _, key := range []string{"from", "to"} {
			if parameters[key]["required"] != true || parameters[key]["schema"].(map[string]any)["format"] != "date-time" {
				t.Fatalf("%s %s must document a required RFC3339 bound: %v", version, key, parameters[key])
			}
		}
		for _, key := range []string{"compare_from", "compare_to", "issue", "field"} {
			schema, declared := parameters[key]["schema"].(map[string]any)
			if !declared || schema["type"] != "string" || parameters[key]["required"] == true {
				t.Fatalf("%s %s must document an optional string parameter: %v", version, key, parameters[key])
			}
			if strings.HasPrefix(key, "compare_") && schema["format"] != "date-time" {
				t.Fatalf("%s %s must document an RFC3339 time: %v", version, key, schema)
			}
		}
		for key, want := range map[string]map[string]any{
			"limit":  {"type": "integer", "minimum": json.Number("1"), "maximum": json.Number("1000"), "default": json.Number("1000")},
			"offset": {"type": "integer", "minimum": json.Number("0"), "default": json.Number("0")},
		} {
			schema, declared := parameters[key]["schema"].(map[string]any)
			if !declared {
				t.Fatalf("%s has no %s schema", version, key)
			}
			for keyword, expected := range want {
				if schema[keyword] != expected {
					t.Fatalf("%s %s %s = %v; want %v", version, key, keyword, schema[keyword], expected)
				}
			}
		}
		compiler := jsonschema.NewCompiler()
		compiler.DefaultDraft(jsonschema.Draft2020)
		location := "https://example.test/" + filepath.Base(path)
		if err := compiler.AddResource(location, document); err != nil {
			t.Fatal(err)
		}
		pointer := strings.ReplaceAll(strings.ReplaceAll(route, "~", "~0"), "/", "~1")
		schema, err := compiler.Compile(location + "#/paths/" + url.PathEscape(pointer) + "/get/responses/200/content/application~1json/schema")
		if err != nil {
			t.Fatalf("compile generated %s response schema: %v", version, err)
		}
		if err := schema.Validate(value); err != nil {
			t.Fatalf("real response violates generated %s schema: %v", version, err)
		}
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(proof.primary["v2"]))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	control := map[string]any{"type": "object", "required": []any{"observations", "next"}, "additionalProperties": false, "properties": map[string]any{"observations": map[string]any{"type": "array"}, "next": map[string]any{"type": "string"}}}
	if err := compiler.AddResource("https://example.test/wrong-envelope", control); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("https://example.test/wrong-envelope")
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err == nil {
		t.Fatal("scratch observations/next OpenAPI envelope accepted the actual items response")
	} else {
		proof.keepJSON(t, "rejected-wrong-openapi.json", map[string]any{"schema": control, "reason": err.Error()})
		t.Logf("rejected scratch observations/next schema: %v", err)
	}
}
