package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func coverageDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.WithCoverageClock(t, storetest.Open(t))
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('COV', 'Coverage', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'COV-' || g, 'COV', g, 'An issue the coverage counts count ' || g, '{"kind":"user","id":"alice"}', 'A'
		 from generate_series(1, 3) g`,
		`select embedding_windows_enqueue('document_block', 'document_block/cov',
		 '[{"suffix":"b1","text":"A window the coverage counts count 1","covers":["b1"]},
		   {"suffix":"b2","text":"A window the coverage counts count 2","covers":["b2"]}]')`,
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		 values ('COV', 1, 'cov/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (910, 'COV', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id) values ('COV', 'counted', 'Counted', '', 910, 1)`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed the coverage corpus: %v\n%s", err, statement)
		}
	}
	takeUpkeepLaneHold(t, database)
	return database
}

func coverageHold(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold: %v", err)
	}
	t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
	if _, err := hold.Exec(ctx, "lock table "+table+" in access exclusive mode"); err != nil {
		t.Fatalf("hold %s: %v", table, err)
	}
	return hold
}

func endHold(t *testing.T, hold pgx.Tx) {
	t.Helper()
	if err := hold.Commit(context.Background()); err != nil {
		t.Fatalf("end the hold: %v", err)
	}
}

func (p *dispatchProcess) coverage(t *testing.T) httpAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url(upkeepCoveragePath), nil)
	if err != nil {
		t.Fatalf("build the coverage request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	request.Host = devSignInHost
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", upkeepCoveragePath, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the coverage answer: %v", err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: body}
}

func requireCoverageRefused(t *testing.T, server *dispatchProcess, code, mention string) {
	t.Helper()
	answer := server.coverage(t)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer.body, &refusal); err != nil || answer.status != http.StatusServiceUnavailable ||
		refusal.Code != code || !strings.Contains(refusal.Error, mention) {
		t.Fatalf("the coverage route answers %s, want 503 %s with an error naming %q", answer, code, mention)
	}
}

func coverageDifference(t *testing.T, database *store.Store, report model.SearchCoverage) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the read of the source: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return strings.Join(statementDifference(t, tx, "upkeep source", upkeepCoverageSource(t), "", report), "\n")
}

func statementDifference(t *testing.T, tx pgx.Tx, side, statement, identity string, report model.SearchCoverage) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), statement, identity)
	if err != nil {
		t.Fatalf("run %s: %v", side, err)
	}
	defer rows.Close()
	kinds := map[string]model.SearchCoverageCounts{
		"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock, "comment_block": report.Kinds.CommentBlock,
		"message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart,
	}
	notIndexed := map[string]int64{}
	for _, kind := range report.NotIndexed {
		notIndexed[kind.Kind] = kind.Items
	}
	var differences []string
	var total model.SearchCoverageCounts
	for rows.Next() {
		var kind string
		var indexed bool
		var items, current, failed int64
		var oldest *int64
		if err := rows.Scan(&kind, &indexed, &items, &current, &failed, &oldest); err != nil {
			t.Fatalf("read %s: %v", side, err)
		}
		if !indexed {
			if counted, ok := notIndexed[kind]; !ok || counted != items {
				differences = append(differences, fmt.Sprintf("%s: the route counts %d, %s %d", kind, counted, side, items))
			}
			delete(notIndexed, kind)
			continue
		}
		if oldest != nil {
			*oldest = max(*oldest, 0)
		}
		want := model.SearchCoverageCounts{Items: items, Current: current, Lacking: items - current - failed, Failed: failed, OldestLackingSeconds: oldest}
		total.Items += want.Items
		total.Current += want.Current
		total.Lacking += want.Lacking
		total.Failed += want.Failed
		if oldest != nil && (total.OldestLackingSeconds == nil || *oldest > *total.OldestLackingSeconds) {
			total.OldestLackingSeconds = oldest
		}
		got, ok := kinds[kind]
		if !ok {
			differences = append(differences, fmt.Sprintf("%s: %s returned an unknown indexed kind", kind, side))
		} else if difference := coverageCountsDifference(kind, side, got, want); difference != "" {
			differences = append(differences, difference)
		}
		delete(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", side, err)
	}
	for kind, got := range kinds {
		if got != (model.SearchCoverageCounts{}) {
			differences = append(differences, fmt.Sprintf("%s: the route answers items %d, current %d, lacking %d, failed %d, oldest %s; %s no row: no item",
				kind, got.Items, got.Current, got.Lacking, got.Failed, coverageAge(got.OldestLackingSeconds), side))
		}
	}
	for kind, counted := range notIndexed {
		differences = append(differences, fmt.Sprintf("%s: the route counts %d, %s no row", kind, counted, side))
	}
	if difference := coverageCountsDifference("total", side, report.Total, total); difference != "" {
		differences = append(differences, difference)
	}
	return differences
}

func coverageCountsDifference(kind, side string, got, want model.SearchCoverageCounts) string {
	a, b := got.OldestLackingSeconds, want.OldestLackingSeconds
	got.OldestLackingSeconds, want.OldestLackingSeconds = nil, nil
	if got == want && (a == nil && b == nil || a != nil && b != nil && *a == *b) {
		return ""
	}
	return fmt.Sprintf("%s: the route answers %+v, oldest %s; %s %+v, oldest %s", kind, got, coverageAge(a), side, want, coverageAge(b))
}

func coverageAge(seconds *int64) string {
	if seconds == nil {
		return "none"
	}
	return fmt.Sprintf("%d s", *seconds)
}

func takeUpkeepLaneHold(t *testing.T, database *store.Store) *duty.Hold {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	hold, err := duty.TryHold(t.Context(), leases, upkeep.HoldName, uuid.New(), duty.HoldOptions{
		TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the search upkeep hold: %v", err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	return hold
}

const upkeepCoveragePath = "/api/v2/search-coverage"

func upkeepCoverageSource(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile("../../internal/dispatch/embedqueue/testdata/head_coverage_query.sql")
	if err != nil {
		t.Fatalf("read the count of the coverage's source: %v", err)
	}
	return string(text)
}

func TestTheCoverageIsExactWhileTheUpkeepIsStopped(t *testing.T) {
	database := storetest.WithCoverageClock(t, storetest.Open(t))
	ctx := t.Context()
	takeUpkeepLaneHold(t, database)

	process := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	process.waitHealthy(t)
	oracle := upkeepCoverageSource(t)
	assert := func() {
		t.Helper()
		storetest.WithCoverageComparison(t, database, func(time.Time) {
			requireCoverageWriterLocks(t, database, true)
			gate, err := upkeep.ReadGate(ctx, database.Pool)
			if err != nil || !gate.On {
				t.Fatalf("the stopped-upkeep comparison needs the upkeep coverage path: gate=%+v, %v", gate, err)
			}
			data := process.call(t, http.MethodGet, upkeepCoveragePath, "", http.StatusOK)
			var report model.SearchCoverage
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if report.Identity != nil {
				t.Fatalf("%s named identity %v, want no embedder", upkeepCoveragePath, report.Identity)
			}
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			differences := statementDifference(t, tx, "upkeep source", oracle, "", report)
			_ = tx.Rollback(ctx)
			if len(differences) != 0 {
				t.Errorf("%s:\n%s", upkeepCoveragePath, strings.Join(differences, "\n"))
			}
		})
		requireCoverageWriterLocks(t, database, false)
	}
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"COV","name":"Coverage"}`, http.StatusCreated)
	created := process.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"COV","title":"An issue with pending marks","spec":"Its initial spec","force":true}`, http.StatusCreated)
	var issue model.Issue
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("issue create returned %s: %v", created, err)
	}
	assert()
	process.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		`{"name":"notes.md","content":"A separate document."}`, http.StatusCreated)
	assert()
	var waiting bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from search_upkeep_marks
		where source = any($1) and source = 'issue_text' and key = $2)`, upkeep.OwnSources, issue.Key).Scan(&waiting); err != nil || !waiting {
		t.Fatalf("the API write's issue mark did not wait for the worker: waiting=%t, %v", waiting, err)
	}
}

func TestANewDatabaseServesExactCoverageWithEitherMigrateStep(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"on", "off"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			database := storetest.WithCoverageClock(t, storetest.Open(t))
			env := stepEnvironment(t, database)
			env["DISPATCH_MIGRATE_STEP"] = step
			if step == "on" {
				releaseResult(t, env, 0, "", "migrate")
			}
			env["DATABASE_URL"] = storetest.CoverageClockDSN(t, database)
			hold := takeUpkeepLaneHold(t, database)
			process := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), dispatchOptions{
				WebDist: env["DISPATCH_WEB_DIST"], Env: env,
			})
			process.waitHealthy(t)
			waitReadyz(t, process)
			assertUpkeepRoutes(t, database, process)
			process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"COV","name":"Coverage"}`, http.StatusCreated)
			process.call(t, http.MethodPost, "/api/v1/issues",
				`{"project":"COV","title":"A write served before a worker ran","force":true}`, http.StatusCreated)
			assertUpkeepRoutes(t, database, process)
			upkeepRequire(t, hold.Release(t.Context()))
			upkeepWaitFor(t, database, "the server to apply the marks of the write",
				`select not exists (select from search_upkeep_marks where source = any($1))`, upkeep.OwnSources)
			assertUpkeepRoutes(t, database, process)
		})
	}
}

func TestAnAPIOnlyServerKeepsCoverageExactWithoutAWorker(t *testing.T) {
	t.Parallel()
	database := storetest.WithCoverageClock(t, storetest.Open(t))
	env := stepEnvironment(t, database)
	env["DISPATCH_MIGRATE_STEP"] = "off"
	env["DISPATCH_ROLES"] = "api"
	env["DATABASE_URL"] = storetest.CoverageClockDSN(t, database)
	process := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), dispatchOptions{
		WebDist: env["DISPATCH_WEB_DIST"], Env: env,
	})
	process.waitHealthy(t)
	waitReadyz(t, process)
	assertUpkeepRoutes(t, database, process)
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"COV","name":"Coverage"}`, http.StatusCreated)
	var issue model.Issue
	created := process.call(t, http.MethodPost, "/api/v1/issues",
		`{"project":"COV","title":"An API-only write with no upkeep worker","force":true}`, http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("issue create returned %s: %v", created, err)
	}
	assertUpkeepRoutes(t, database, process)
	process.call(t, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		`{"title":"An API-only edit with no upkeep worker"}`, http.StatusOK)
	assertUpkeepRoutes(t, database, process)
	if !upkeepSQLBool(t, database, `select exists (select from search_upkeep_marks where source = any($1))`, upkeep.OwnSources) {
		t.Fatal("the api-only process applied its own marks, so the routes did not count without a worker")
	}
}

func TestTheCoverageReadsTheHeldEpochAndReleasesIt(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	process := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	process.waitHealthy(t)
	const pending = "2001-02-03 04:05:06Z"
	upkeepExec(t, database, `update embedding_queue set pending_since = $1::timestamptz where kind = 'document_block'`, pending)
	var held time.Time
	storetest.WithCoverageComparison(t, database, func(epoch time.Time) {
		requireCoverageWriterLocks(t, database, true)
		gate, err := upkeep.ReadGate(t.Context(), database.Pool)
		if err != nil || !gate.On {
			t.Fatalf("the held-epoch comparison needs the upkeep coverage path: gate=%+v, %v", gate, err)
		}
		held = epoch
		epoch = epoch.Add(-10 * time.Second)
		if _, err := database.Pool.Exec(t.Context(), `update test_coverage_clock.epoch set at = $1 where id`, epoch); err != nil {
			t.Fatalf("hold the clock behind PostgreSQL's: %v", err)
		}
		var now time.Time
		var schema string
		var want int64
		if err := database.Pool.QueryRow(t.Context(), `select now(), current_schema(),
			floor(extract(epoch from $1::timestamptz - $2::timestamptz))::bigint`, epoch, pending).Scan(&now, &schema, &want); err != nil {
			t.Fatal(err)
		}
		if !now.Equal(epoch) || schema != "public" || want <= 0 {
			t.Fatalf("oracle clock=%s, schema=%q, age=%d; want held epoch %s, public and a nonzero age", now, schema, want, epoch)
		}
		var report model.SearchCoverage
		if err := json.Unmarshal(process.call(t, http.MethodGet, upkeepCoveragePath, "", http.StatusOK), &report); err != nil {
			t.Fatal(err)
		}
		if report.Identity != nil {
			t.Fatalf("%s named identity %v, want no embedder", upkeepCoveragePath, report.Identity)
		}
		if age := report.Total.OldestLackingSeconds; age == nil || *age != want {
			t.Fatalf("%s oldest age=%s, want held epoch minus known pending time: %d", upkeepCoveragePath, coverageAge(age), want)
		}
		if difference := coverageDifference(t, database, report); difference != "" {
			t.Errorf("%s:\n%s", upkeepCoveragePath, difference)
		}
	})
	var realClock bool
	if err := database.Pool.QueryRow(t.Context(), `select now() = pg_catalog.now()
		and (select at is null from test_coverage_clock.epoch where id) and now() > $1`, held).Scan(&realClock); err != nil || !realClock {
		t.Fatalf("released comparison did not restore real PostgreSQL time: real=%t, %v", realClock, err)
	}
	requireCoverageWriterLocks(t, database, false)
}

func requireCoverageWriterLocks(t *testing.T, database *store.Store, blocked bool) {
	t.Helper()
	tables := []string{
		"artifact_version_forms", "artifact_versions", "artifacts", "check_results", "components",
		"embeddings", "handoffs", "issues", "route_roster", "search_upkeep_state",
		"server_process_excerpts_owed_by_document", "server_process_keyword_spec_vectors",
		"server_process_search_upkeep", "server_processes",
		"embedding_queue", "search_upkeep_counts", "search_upkeep_issues",
		"search_upkeep_mark_texts", "search_upkeep_marks", "search_upkeep_window_ages",
	}
	for _, table := range tables {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin a separate coverage writer for %s: %v", table, err)
		}
		_, lockErr := tx.Exec(t.Context(), "lock table "+pgx.Identifier{"public", table}.Sanitize()+" in row exclusive mode nowait")
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = tx.Rollback(cleanup)
		cancel()
		if err != nil {
			t.Fatalf("release the separate coverage writer for %s: %v", table, err)
		}
		if blocked {
			if !store.ReadSQLState(lockErr).Is(pgerrcode.LockNotAvailable) {
				t.Errorf("coverage comparison did not exclude a writer: table=%s error=%v; want SQLSTATE %s", table, lockErr, pgerrcode.LockNotAvailable)
			}
		} else if lockErr != nil {
			t.Errorf("released comparison still blocks a coverage writer: table=%s error=%v", table, lockErr)
		}
	}
}

var devEmbedderOptions = dispatchOptions{Env: map[string]string{
	"DISPATCH_DEV_SIGNIN":              "1",
	"DISPATCH_DEV_EMBEDDER":            "1",
	"DISPATCH_IDENTITY":                "cookie",
	"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
	"DISPATCH_INSECURE_COOKIE":         "1",
	"DISPATCH_SERVER_URL":              "http://" + devSignInHost,
}}

func TestTheCoverageRouteAnswersFoldBehindPastTheBound(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	process := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	process.waitHealthy(t)
	upkeepExec(t, database, `insert into search_upkeep_marks (source, kind, items)
		select 'count', 'component', 1 from generate_series(1, 100001)`)
	requireCoverageRefused(t, process, "SEARCH_COVERAGE_FOLD_BEHIND", "100,000")
}

func TestTheCoverageRouteAnswersItsTimeoutAt503(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	process := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms",
	}})
	process.waitHealthy(t)
	coverageHold(t, database, "search_upkeep_counts")
	requireCoverageRefused(t, process, "SEARCH_COVERAGE_TIMEOUT", "200ms")
}

func upkeepExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	_, err := db.Pool.Exec(t.Context(), sql, args...)
	upkeepRequire(t, err)
}

func upkeepRequire(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func upkeepSQLBool(t *testing.T, db *store.Store, sql string, args ...any) bool {
	t.Helper()
	var yes bool
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), sql, args...).Scan(&yes))
	return yes
}

func upkeepWaitFor(t *testing.T, db *store.Store, what, sql string, args ...any) {
	t.Helper()
	upkeepWaitNudging(t, db, what, func(context.Context) error { return nil }, sql, args...)
}

func upkeepWaitNudging(t *testing.T, db *store.Store, what string, nudge func(context.Context) error, sql string, args ...any) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, what, func() (error, bool) {
		var yes bool
		if err := db.Pool.QueryRow(reading, sql, args...).Scan(&yes); err != nil || yes {
			return err, yes
		}
		return nudge(reading), false
	})
}

func readUpkeepCoverage(t *testing.T, p *dispatchProcess) model.SearchCoverage {
	t.Helper()
	answer := p.send(t, http.MethodGet, upkeepCoveragePath, "", upkeepAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("%s: %s", upkeepCoveragePath, answer)
	}
	var report model.SearchCoverage
	upkeepRequire(t, json.Unmarshal(answer.body, &report))
	return report
}

func upkeepAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func assertUpkeepRoutes(t *testing.T, db *store.Store, ps ...*dispatchProcess) {
	t.Helper()
	source := upkeepCoverageSource(t)
	storetest.WithCoverageComparison(t, db, func(time.Time) {
		gate, err := upkeep.ReadGate(t.Context(), db.Pool)
		if err != nil || !gate.On {
			t.Fatalf("the comparison needs the upkeep coverage path: gate=%+v, %v", gate, err)
		}
		tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
		upkeepRequire(t, err)
		defer tx.Rollback(t.Context())
		for _, p := range ps {
			report := readUpkeepCoverage(t, p)
			identity := ""
			if report.Identity != nil {
				identity = *report.Identity
			}
			if difference := statementDifference(t, tx, "source", source, identity, report); len(difference) != 0 {
				t.Errorf("%s: %s", upkeepCoveragePath, strings.Join(difference, "; "))
			}
		}
	})
}

func waitForBlockIndex(t *testing.T, db *store.Store, what, sql string, args ...any) {
	t.Helper()
	upkeepWaitNudging(t, db, what, func(ctx context.Context) error {
		_, err := db.Pool.Exec(ctx, `select pg_notify('dispatch_test_block_index', '')`)
		return err
	}, sql, args...)
}
