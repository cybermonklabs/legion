package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

var coverageRecountedLine = logLine("dispatch embedqueue: coverage counts recounted")

const embedqueueTestdata = "../../internal/dispatch/embedqueue/testdata"

type coverageOracles struct {
	before, route, routeSettings string
}

func readCoverageOracle(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(embedqueueTestdata, name))
	if err != nil {
		t.Fatalf("read embedqueue's frozen coverage text: %v", err)
	}
	return string(text)
}

func readCoverageOracles(t *testing.T) coverageOracles {
	t.Helper()
	return coverageOracles{
		before:        readCoverageOracle(t, "main_coverage_query.sql"),
		route:         readCoverageOracle(t, "main_route_coverage_statement.sql"),
		routeSettings: readCoverageOracle(t, "main_route_coverage_settings.sql"),
	}
}

func coverageDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.WithCoverageClock(t, storetest.Open(t))
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('COV', 'Coverage', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'COV-' || g, 'COV', g, 'An issue the coverage counts count ' || g, '{"kind":"user","id":"alice"}', 'A'
		 from generate_series(1, 3) g`,
		`select embeddings_enqueue_window('document_block', 'document_block/cov#b' || g, 'A window the coverage counts count ' || g, array['b1'])
		 from generate_series(1, 2) g`,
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

const coverageApplication = "dispatch-coverage"

func coverageOptions(options dispatchOptions) dispatchOptions {
	options.Env = namedApplication(options.Env, coverageApplication)
	return options
}

// requireRecountHeld waits for a backend of the coverage server (coverageOptions) running the
// recount of the components to queue behind hold, so no other backend's lock wait answers for it.
func requireRecountHeld(t *testing.T, database *store.Store, hold pgx.Tx) {
	t.Helper()
	statement := embedqueue.RecountStatementOf("component")
	if statement == "" {
		t.Fatal("embedqueue counts no group of kind component, so no recount reads components")
	}
	t.Log("waiting for the server's recount to wait on the hold")
	storetest.WaitForSessionBehind(t, database, hold, coverageApplication, statement)
}

func requireHeld(t *testing.T, hold pgx.Tx, what string) { //nolint:unused,nolintlint // used by the twobuild rows
	t.Helper()
	t.Logf("waiting for the server's %s to wait on the hold", what)
	storetest.WaitForLockWaiters(t, hold, 1)
}

func (p *dispatchProcess) coverage(t *testing.T) httpAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/api/v1/search/coverage"), nil)
	if err != nil {
		t.Fatalf("build the coverage request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	request.Host = devSignInHost
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /api/v1/search/coverage: %v", err)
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

func requireHealthy(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if answer := p.send(t, http.MethodGet, "/healthz", "", nil); answer.status != http.StatusOK {
		t.Fatalf("/healthz answers %s, want 200: the server keeps serving", answer)
	}
}

func coverageDifference(t *testing.T, database *store.Store, oracles coverageOracles, report model.SearchCoverage) string {
	t.Helper()
	identity := ""
	if report.Identity != nil {
		identity = *report.Identity
	}
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot main's statements read: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	differences := statementDifference(t, tx, "mainCoverageQuery", oracles.before, identity, report)
	if _, err := tx.Exec(ctx, oracles.routeSettings); err != nil {
		t.Fatalf("set the settings main ran its route statement under: %v", err)
	}
	differences = append(differences, statementDifference(t, tx, "mainRouteCoverageStatement", oracles.route, identity, report)...)
	return strings.Join(differences, "\n")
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

var upkeepCoveragePaths = []string{"/api/v1/search/coverage", "/api/v2/search-coverage"}

func upkeepCoverageSource(t *testing.T) string {
	t.Helper()
	return readCoverageOracle(t, "head_coverage_query.sql")
}

func TestTheCoverageRoutesAreExactWhileTheUpkeepIsStopped(t *testing.T) {
	database := storetest.WithCoverageClock(t, storetest.Open(t))
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
		t.Fatal(err)
	}
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.ForAll(upkeep.LeaseCallers()...)
	if err != nil {
		t.Fatal(err)
	}
	worker, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(worker, upkeep.Config{Leases: leases})
	}()
	testwait.Eventually(t, "coverage to activate before the server starts", func() bool {
		gate, err := upkeep.ReadGate(ctx, database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return gate.On
	})
	stop()
	testwait.Receive(t, "the search upkeep worker to stop", done)
	takeUpkeepLaneHold(t, database)

	process := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	process.waitHealthy(t)
	oracle := upkeepCoverageSource(t)
	assert := func() {
		t.Helper()
		storetest.WithCoverageComparison(t, database, true, func(time.Time) {
			requireCoverageWriterLocks(t, database, true, true)
			gate, err := upkeep.ReadGate(ctx, database.Pool)
			if err != nil || !gate.On {
				t.Fatalf("the stopped-upkeep comparison needs the upkeep coverage path: gate=%+v, %v", gate, err)
			}
			for _, path := range upkeepCoveragePaths {
				data := process.call(t, http.MethodGet, path, "", http.StatusOK)
				var report model.SearchCoverage
				if err := json.Unmarshal(data, &report); err != nil {
					t.Fatal(err)
				}
				if report.Identity != nil {
					t.Fatalf("%s named identity %v, want no embedder", path, report.Identity)
				}
				tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				differences := statementDifference(t, tx, "upkeep source", oracle, "", report)
				_ = tx.Rollback(ctx)
				if len(differences) != 0 {
					t.Errorf("%s:\n%s", path, strings.Join(differences, "\n"))
				}
			}
		})
		requireCoverageWriterLocks(t, database, true, false)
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

func TestTheCoverageRoutesReadTheHeldEpochAndReleaseIt(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	process := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	process.waitHealthy(t)
	process.awaitLoggedLine(t, coverageRecountedLine)
	const pending = "2001-02-03 04:05:06Z"
	pendingWrite, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pendingWrite.Rollback(context.Background()) }()
	if _, err := pendingWrite.Exec(t.Context(), `update issues set created_at = $1::timestamptz`, pending); err != nil {
		t.Fatal(err)
	}
	if _, err := pendingWrite.Exec(t.Context(), `update embeddings set pending_since = $1::timestamptz`, pending); err != nil {
		t.Fatal(err)
	}
	if err := pendingWrite.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	oracles := readCoverageOracles(t)
	var held time.Time
	storetest.WithCoverageComparison(t, database, false, func(epoch time.Time) {
		requireCoverageWriterLocks(t, database, false, true)
		gate, err := upkeep.ReadGate(t.Context(), database.Pool)
		if err != nil || gate.On {
			t.Fatalf("the held-epoch comparison needs the kept coverage path: gate=%+v, %v", gate, err)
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
		for _, path := range upkeepCoveragePaths {
			var report model.SearchCoverage
			if err := json.Unmarshal(process.call(t, http.MethodGet, path, "", http.StatusOK), &report); err != nil {
				t.Fatal(err)
			}
			if report.Identity != nil {
				t.Fatalf("%s named identity %v, want no embedder", path, report.Identity)
			}
			if age := report.Total.OldestLackingSeconds; age == nil || *age != want {
				t.Fatalf("%s oldest age=%s, want held epoch minus known pending time: %d", path, coverageAge(age), want)
			}
			if difference := coverageDifference(t, database, oracles, report); difference != "" {
				t.Errorf("%s:\n%s", path, difference)
			}
		}
	})
	var realClock bool
	if err := database.Pool.QueryRow(t.Context(), `select now() = pg_catalog.now()
		and (select at is null from test_coverage_clock.epoch where id) and now() > $1`, held).Scan(&realClock); err != nil || !realClock {
		t.Fatalf("released comparison did not restore real PostgreSQL time: real=%t, %v", realClock, err)
	}
	requireCoverageWriterLocks(t, database, false, false)
}

func requireCoverageWriterLocks(t *testing.T, database *store.Store, upkeep, blocked bool) {
	t.Helper()
	tables := storetest.CoverageComparisonTables(upkeep)
	for _, table := range coverageOracleTables(t, database, upkeep) {
		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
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
				t.Errorf("coverage comparison did not exclude a writer: upkeep=%t table=%s error=%v; want SQLSTATE %s", upkeep, table, lockErr, pgerrcode.LockNotAvailable)
			}
		} else if lockErr != nil {
			t.Errorf("released comparison still blocks a coverage writer: upkeep=%t table=%s error=%v", upkeep, table, lockErr)
		}
	}
}

func coverageOracleTables(t *testing.T, database *store.Store, upkeep bool) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the read of the tables the coverage oracle reads: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	read := func(statement string) {
		t.Helper()
		rows, err := tx.Query(ctx, statement, "")
		if err != nil {
			t.Fatalf("run the coverage oracle: upkeep=%t: %v", upkeep, err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the coverage oracle: upkeep=%t: %v", upkeep, err)
		}
	}
	if upkeep {
		read(upkeepCoverageSource(t))
	} else {
		oracles := readCoverageOracles(t)
		read(oracles.before)
		if _, err := tx.Exec(ctx, oracles.routeSettings); err != nil {
			t.Fatalf("set the settings main ran its route statement under: %v", err)
		}
		read(oracles.route)
	}
	var tables []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct c.relname::text order by c.relname::text), '{}')
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
			and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`).Scan(&tables); err != nil {
		t.Fatalf("read the tables the coverage oracle locked: %v", err)
	}
	if len(tables) == 0 {
		t.Fatalf("the coverage oracle read no table: upkeep=%t", upkeep)
	}
	return tables
}

func requireCoverageIsMains(t *testing.T, server *dispatchProcess, database *store.Store) {
	t.Helper()
	oracles := readCoverageOracles(t)
	storetest.WithCoverageComparison(t, database, false, func(time.Time) {
		gate, err := upkeep.ReadGate(t.Context(), database.Pool)
		if err != nil || gate.On {
			t.Fatalf("main's oracle needs the kept coverage path: gate=%+v, %v", gate, err)
		}
		answer := server.coverage(t)
		if answer.status != http.StatusOK {
			t.Fatalf("the coverage route answers %s, want 200 with the kept counts", answer)
		}
		var report model.SearchCoverage
		if err := json.Unmarshal(answer.body, &report); err != nil {
			t.Fatalf("read the coverage route's answer: %v\n%s", err, answer.body)
		}
		if difference := coverageDifference(t, database, oracles, report); difference != "" {
			t.Errorf("the route differs from main's statements:\n%s", difference)
		}
	})
}

var devEmbedderOptions = dispatchOptions{Env: map[string]string{
	"DISPATCH_DEV_SIGNIN":              "1",
	"DISPATCH_DEV_EMBEDDER":            "1",
	"DISPATCH_IDENTITY":                "cookie",
	"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
	"DISPATCH_INSECURE_COOKIE":         "1",
	"DISPATCH_SERVER_URL":              "http://" + devSignInHost,
}}

func TestAServerListensBeforeItsRecountEnds(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		options dispatchOptions
	}{{"no embedder", dispatchOptions{}}, {"the dev embedder", devEmbedderOptions}} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			database := coverageDatabase(t)
			hold := coverageHold(t, database, "components")
			process := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), coverageOptions(run.options))
			requireRecountHeld(t, database, hold)
			requireHealthy(t, process)
			answer := process.coverage(t)
			var kept model.SearchCoverage
			if err := json.Unmarshal(answer.body, &kept); err != nil || answer.status != http.StatusOK ||
				kept.Kinds.Issue.Items != 3 || kept.Kinds.DocumentBlock.Items != 2 {
				t.Fatalf("while the recount is held the coverage route answers %s, want 200 with the counts the writes kept: 3 issues and 2 document windows", answer)
			}
			process.awaitLinesQueuedSoFar(t)
			if process.loggedLine(coverageRecountedLine) {
				t.Fatal("the recount ended while it was held")
			}

			endHold(t, hold)
			process.awaitLoggedLine(t, coverageRecountedLine)
			requireCoverageIsMains(t, process, database)
		})
	}
}

func TestARecountCutOffByAStopRunsAgainAtTheNextStart(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	// With no count kept, only a recount can make the route's counts main's again.
	if _, err := database.Pool.Exec(context.Background(), `truncate search_coverage_counts, search_coverage_deltas`); err != nil {
		t.Fatalf("empty the kept counts: %v", err)
	}
	hold := coverageHold(t, database, "components")
	first := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), coverageOptions(dispatchOptions{}))
	first.waitHealthy(t)
	requireRecountHeld(t, database, hold)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	if first.loggedLine(coverageRecountedLine) {
		t.Fatalf("a recount cut off by a stop logged its end:\n%s", first.Output.String())
	}
	endHold(t, hold)

	second := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	second.waitHealthy(t)
	second.awaitLoggedLine(t, coverageRecountedLine)
	requireCoverageIsMains(t, second, database)
}

func TestTheCoverageRouteAnswersFoldBehindPastTheBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := coverageDatabase(t)
	process := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	process.waitHealthy(t)
	process.awaitLoggedLine(t, coverageRecountedLine)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection that holds the counts lock: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext('search-coverage-counts'))`); err != nil {
		t.Fatalf("hold the counts lock: %v", err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), `select pg_advisory_unlock_all()`) }()
	if _, err := conn.Exec(ctx, `
		insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'component', '', false, false, case when g = 100001 then 0 when g % 2 = 0 then 1 else -1 end
		from generate_series(1, 100001) g`); err != nil {
		t.Fatalf("leave 100,001 delta rows unfolded: %v", err)
	}
	requireCoverageRefused(t, process, "SEARCH_COVERAGE_FOLD_BEHIND", "100,000")
}

func TestTheCoverageRouteAnswersItsTimeoutAt503(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	process := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms",
	}})
	process.waitHealthy(t)
	process.awaitLoggedLine(t, coverageRecountedLine)
	coverageHold(t, database, "search_coverage_counts")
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

func readUpkeepCoverage(t *testing.T, p *dispatchProcess, path string) model.SearchCoverage {
	t.Helper()
	answer := p.send(t, http.MethodGet, path, "", upkeepAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("%s: %s", path, answer)
	}
	var report model.SearchCoverage
	upkeepRequire(t, json.Unmarshal(answer.body, &report))
	return report
}

func upkeepAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func assertUpkeepRoutes(t *testing.T, db *store.Store, source string, ps ...*dispatchProcess) {
	t.Helper()
	storetest.WithCoverageComparison(t, db, source == upkeepCoverageSource(t), func(time.Time) {
		gate, err := upkeep.ReadGate(t.Context(), db.Pool)
		if err != nil || gate.On != (source == upkeepCoverageSource(t)) {
			t.Fatalf("the selected oracle and protected coverage path disagree: gate=%+v, %v", gate, err)
		}
		tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
		upkeepRequire(t, err)
		defer tx.Rollback(t.Context())
		for _, p := range ps {
			for _, path := range upkeepCoveragePaths {
				report := readUpkeepCoverage(t, p, path)
				identity := ""
				if report.Identity != nil {
					identity = *report.Identity
				}
				if difference := statementDifference(t, tx, "source", source, identity, report); len(difference) != 0 {
					t.Errorf("%s: %s", path, strings.Join(difference, "; "))
				}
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
