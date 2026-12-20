package pgplan

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The live tests run on a table shaped as claims is for its reads: its key columns and the indexes
// of the daemon's claims, with a pad column a test fills to spread the rows over more pages.
const claimsTable = `create table claims (token text primary key, project text not null, tree text not null,
	issue text not null, state text not null, session text not null default '', pad text not null default '');
create index claims_issue on claims (issue, project);
create index claims_tree on claims (tree);
create index claims_project on claims (project, token collate "C");
create index claims_session on claims (md5(session)) where session <> '';
create table declines (issue text primary key)`

// liveTemplate is a database holding claimsTable, seeded by seed, with every connection to it
// closed, so Copy can copy it.
func liveTemplate(t *testing.T, seed ...string) string {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.Database(t, "pgplan_live")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open the template: %v", err)
	}
	defer pool.Close()
	for _, statement := range append([]string{claimsTable}, seed...) {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, err := pool.Exec(ctx, "vacuum (index_cleanup on, analyze) claims"); err != nil {
		t.Fatalf("vacuum the template: %v", err)
	}
	return dsn
}

// onePool is a pool of one connection on dsn with meter as its tracer (none where meter is nil),
// so a measurement on it finds no other backend of the test's own.
func onePool(t *testing.T, dsn string, meter *Meter) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns, config.MinConns = 1, 0
	if meter != nil {
		config.ConnConfig.Tracer = meter
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// inTx runs body in a transaction of pool that it rolls back, through meter's Tx.
func inTx(t *testing.T, pool *pgxpool.Pool, meter *Meter, body func(pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if meter != nil {
		body(meter.Tx(tx))
		return
	}
	body(tx)
}

func exec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func query(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	rows, err := tx.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	for rows.Next() {
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// onlyStatement is the one statement meter measured.
func onlyStatement(t *testing.T, meter *Meter) *Statement {
	t.Helper()
	statements := meter.Statements()
	if len(statements) != 1 {
		t.Fatalf("the meter measured %d statements, want one", len(statements))
	}
	if len(statements[0].Measured) != 2 {
		t.Fatalf("the meter measured %d plan forms of\n%s\nwant two", len(statements[0].Measured), statements[0].SQL)
	}
	return statements[0]
}

// recording is a testing.TB that keeps each failure the Meter reports, so a test can hold a
// measurement to failing.
type recording struct {
	testing.TB
	mu       sync.Mutex
	failures []string
}

func (r *recording) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recording) Error(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprint(args...))
}

func (r *recording) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.failures, "\n")
}

// A probe that reads one extra row removed by its filter in one loop of three is counted: the
// plan's per-loop average of the rows its filter removed rounds that row away, so a bound read
// from the plan would pass where the counters fail it.
func TestAnExtraRowInOneProbeFailsABoundThePlansAveragesPass(t *testing.T) {
	t.Parallel()
	dsn := Copy(t, liveTemplate(t,
		`insert into claims (token, project, tree, issue, state)
			select 'legion-p-' || g, 'p', 'T-' || g, 'I-' || g, 'idle' from generate_series(1, 2000) g`,
		`insert into claims (token, project, tree, issue, state) values
			('a1', 'p', 'T', 'A', 'idle'), ('a2', 'p', 'T', 'A', 'idle'),
			('b1', 'p', 'T', 'B', 'idle'), ('b2', 'p', 'T', 'B', 'idle'),
			('c1', 'p', 'T', 'C', 'idle'), ('c2', 'p', 'T', 'C', 'idle'), ('c3', 'p', 'T', 'C', 'gone')`))
	meter := New(t, "claims")
	pool := onePool(t, dsn, nil)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		exec(t, tx, "set local enable_seqscan = off")
		exec(t, tx, "set local enable_bitmapscan = off")
		exec(t, tx, "set local enable_hashjoin = off")
		exec(t, tx, "set local enable_mergejoin = off")
		exec(t, tx, "set local enable_material = off")
		query(t, tx, `select c.token from (values ('A'), ('B'), ('C')) v(issue)
			join lateral (select token from claims where issue = v.issue and project = $1 and state <> 'gone') c on true`, "p")
	})
	statement := onlyStatement(t, meter)
	for _, measured := range statement.Measured {
		scans := IndexScans(t, measured.Plan, "claims")
		if len(scans) != 1 || scans[0].Loops != 3 {
			t.Fatalf("the %s plan's scans = %v, want one scan in three loops", measured.Form, scans)
		}
		if averaged := (scans[0].Rows + scans[0].RowsRemovedByFilter) * scans[0].Loops; averaged != 6 {
			t.Fatalf("the plan's averages give %v rows, want 6: the extra row must round away", averaged)
		}
		if measured.RowsRead != 7 {
			t.Errorf("the %s plan read %d rows, want 7: the three issues' claims", measured.Form, measured.RowsRead)
		}
	}
	breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: 6}}})
	if len(breaches) == 0 {
		t.Fatal("a bound of 6 rows passes a statement whose probes read 7")
	}
}

// Two probes of one issue, one keyed by the project alone and one that reads nothing, stay within
// the sum of two scans of the issue's claims, and still fail on the first probe's condition.
func TestAProbeKeyedByTheProjectAloneFailsThoughTheTotalPasses(t *testing.T) {
	t.Parallel()
	dsn := Copy(t, liveTemplate(t, `insert into claims (token, project, tree, issue, state) values
		('x1', 'p', 'T', 'X', 'idle'), ('y1', 'p', 'T', 'Y', 'idle')`))
	meter := New(t, "claims")
	pool := onePool(t, dsn, nil)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		exec(t, tx, "set local enable_seqscan = off")
		query(t, tx, `select (select count(*) from claims where project = $1),
			(select count(*) from claims where issue = $2 and project = $1 and state = 'none')`, "p", "Z")
	})
	statement := onlyStatement(t, meter)
	for _, measured := range statement.Measured {
		if measured.RowsRead > 2 {
			t.Fatalf("the %s plan read %d rows, want at most 2, the sum of two scans of one claim", measured.Form, measured.RowsRead)
		}
	}
	bound := Bound{Scans: []Scan{
		{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: 1},
		{Index: "claims_project", Key: []string{"issue", "project"}, Rows: 1},
	}}
	breaches := strings.Join(Breaches(t, statement, "claims", bound), "\n")
	if !strings.Contains(breaches, "no equality on issue") {
		t.Fatalf("the bound passes a probe keyed by the project alone: %q", breaches)
	}
}

// lossyTemplate is a template whose 'legion' rows fill enough pages, mixed with 'other' rows, that
// a 64 kB bitmap of them goes lossy and its recheck removes the 'other' rows of its lossy pages.
func lossyTemplate(t *testing.T) string {
	t.Helper()
	return liveTemplate(t, `insert into claims (token, project, tree, issue, state, pad)
		select 'legion-' || case when g % 10 = 0 then 'other' else 'legion' end || '-' || g,
			case when g % 10 = 0 then 'other' else 'legion' end, 'T-' || (g / 20), 'I-' || (g / 5),
			case when g % 7 = 0 then 'queued' else 'idle' end, repeat('p', 1200)
		from generate_series(1, 12000) g order by md5(g::text)`)
}

const lossySettings = "set local work_mem = '64kB'; set local enable_indexscan = off; set local enable_seqscan = off; " +
	"set local enable_hashjoin = off; set local enable_mergejoin = off; set local enable_material = off"

// A lossy bitmap heap scan run in three loops fetches exactly what its three loops run alone
// report: the counters count each heap row it examines, where its own plan gives averages.
func TestALossyScanInThreeLoopsFetchesWhatItsLoopsReportAlone(t *testing.T) {
	t.Parallel()
	dsn := Copy(t, lossyTemplate(t))
	pool := onePool(t, dsn, nil)
	ctx := context.Background()
	var oneLoops float64
	for _, project := range []string{"legion", "other", "legion"} {
		inTx(t, pool, nil, func(tx pgx.Tx) {
			exec(t, tx, lossySettings)
			var raw []byte
			if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) select token from claims where project = $1 and state <> 'queued'", project).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			for _, node := range Nodes(t, OnePlan(t, raw)) {
				if node.Type == "Bitmap Heap Scan" {
					oneLoops += node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck
				}
			}
		})
	}
	meter := New(t, "claims")
	inTx(t, pool, meter, func(tx pgx.Tx) {
		exec(t, tx, lossySettings)
		query(t, tx, `select c.token from (values ('legion'), ('other'), ('legion')) v(project)
			join lateral (select token from claims where project = v.project and state <> 'queued') c on true`)
	})
	statement := onlyStatement(t, meter)
	for _, measured := range statement.Measured {
		lossy := LossyScans(t, measured.Plan, "claims")
		if len(lossy) != 1 {
			t.Fatalf("the %s plan holds %d lossy scans, want one: the fixture must make the bitmap lossy", measured.Form, len(lossy))
		}
		if measured.HeapRowsFetched != int64(oneLoops) {
			t.Errorf("the %s plan fetched %d heap rows, want %v, what its three loops report alone", measured.Form, measured.HeapRowsFetched, oneLoops)
		}
		averaged := (lossy[0].Rows + lossy[0].RowsRemovedByFilter + lossy[0].RowsRemovedByIndexRecheck) * lossy[0].Loops
		t.Logf("the %s plan's own averages give %v heap rows; the counters give %d", measured.Form, averaged, measured.HeapRowsFetched)
	}
}

func pointTemplate(t *testing.T) string {
	t.Helper()
	return liveTemplate(t, `insert into claims (token, project, tree, issue, state)
		select 't' || lpad(g::text, 6, '0'), 'p', 'T-' || (g / 20), 'I-' || (g / 5), 'idle' from generate_series(1, 20000) g`)
}

// A primary-key lookup of one claim that reads a column its index does not hold fetches one heap
// row.
func TestAPrimaryKeyLookupFetchesOneHeapRow(t *testing.T) {
	t.Parallel()
	meter := New(t, "claims")
	pool := onePool(t, Copy(t, pointTemplate(t)), nil)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		query(t, tx, "select state from claims where token = $1", "t000042")
	})
	for _, measured := range onlyStatement(t, meter).Measured {
		if measured.HeapRowsFetched != 1 || measured.RowsRead != 1 {
			t.Errorf("the %s plan read %d entries and fetched %d heap rows, want 1 and 1", measured.Form, measured.RowsRead, measured.HeapRowsFetched)
		}
	}
}

// A read past the last token reads no row in either plan form, while a plan-only EXPLAIN of it
// moves the counters through its planner's probe of the index's end.
func TestAReadPastTheLastTokenCountsNoPlanningProbe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	meter := New(t, "claims")
	pool := onePool(t, Copy(t, pointTemplate(t)), nil)
	var planning int64
	inTx(t, pool, nil, func(tx pgx.Tx) {
		before, err := sample(ctx, tx, "claims")
		if err != nil {
			t.Fatal(err)
		}
		exec(t, tx, "explain select token from claims where token > 't999990'")
		after, err := sample(ctx, tx, "claims")
		if err != nil {
			t.Fatal(err)
		}
		planning = after.returned - before.returned + after.searches - before.searches
	})
	if planning == 0 {
		t.Fatal("a plan-only EXPLAIN past the last token moved no counter: the planner's probe is not what this test holds")
	}
	inTx(t, pool, meter, func(tx pgx.Tx) {
		query(t, tx, "select token from claims where token > $1", "t999990")
	})
	for _, measured := range onlyStatement(t, meter).Measured {
		if measured.RowsRead != 0 {
			t.Errorf("the %s plan read %d rows past the last token, want 0", measured.Form, measured.RowsRead)
		}
	}
}

// After the highest tokens are deleted and committed, a read past the end reads only the dead
// entries its own scan meets, in each of three measurements in a row while the planner's probes
// kill entries: each measurement holds its execution alone.
func TestAReadPastDeletedTokensCountsOnlyItsOwnScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := onePool(t, Copy(t, pointTemplate(t)), nil)
	if _, err := pool.Exec(ctx, "delete from claims where token > 't015000'"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		meter := New(t, "claims")
		inTx(t, pool, meter, func(tx pgx.Tx) {
			query(t, tx, "select token from claims where token > $1", "t014990")
		})
		for _, measured := range onlyStatement(t, meter).Measured {
			if measured.RowsRead > 5000+10 {
				t.Errorf("measurement %d, %s plan: read %d entries, more than the 10 live and 5,000 dead entries past its value", i+1, measured.Form, measured.RowsRead)
			}
			t.Logf("measurement %d, %s plan: %d entries read", i+1, measured.Form, measured.RowsRead)
		}
	}
}

// A sealed database refuses each write of claims, a rolled-back one too, naming the database.
func TestASealedDatabaseRefusesAWriteOfClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := onePool(t, Copy(t, pointTemplate(t)), nil)
	Seal(t, pool, "claims")
	var name string
	if err := pool.QueryRow(ctx, "select current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, "insert into claims (token, project, tree, issue, state) values ('n', 'p', 'T', 'I', 'idle')")
	_ = tx.Rollback(ctx)
	if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "pgplan") {
		t.Fatalf("a write of claims on a sealed database answered %v, want the seal's refusal naming %s", err, name)
	}
}

// writesTemplate is a roomy template the write tests copy, so a write of a column no index reads
// stays HOT.
func writesTemplate(t *testing.T) string {
	t.Helper()
	dsn := pointTemplate(t)
	pool := onePool(t, dsn, nil)
	Roomy(t, pool, "claims")
	pool.Close()
	return dsn
}

func writesOn(template string) func(testing.TB) *pgxpool.Pool {
	return func(tb testing.TB) *pgxpool.Pool {
		pool, err := pgxpool.New(context.Background(), Copy(tb, template))
		if err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(pool.Close)
		return pool
	}
}

const upsert = `insert into claims (token, project, tree, issue, state) values ($1, $2, $3, $4, $5)
	on conflict (token) do update set tree = excluded.tree, state = excluded.state`

// A write that changes an indexed column is not HOT and leaves an old version a later read of its
// token meets: the read passes with 2 entries read, its claim and that version, and the Meter
// records the write; a HOT write leaves none.
func TestAWriteThatIsNotHOTAllowsItsOldVersionAndNoMore(t *testing.T) {
	t.Parallel()
	template := writesTemplate(t)
	for _, c := range []struct {
		name, tree string
		notHOT     int
		read       int64
	}{
		{name: "a move to another tree", tree: "T-moved", notHOT: 1, read: 2},
		{name: "a write of its state alone", tree: "T-2", notHOT: 0, read: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			meter := New(t, "claims", WritesOn(writesOn(template)))
			pool := onePool(t, Copy(t, template), nil)
			inTx(t, pool, meter, func(tx pgx.Tx) {
				exec(t, tx, upsert, "t000042", "p", c.tree, "I-8", "working")
				query(t, tx, "select state from claims where token = $1", "t000042")
			})
			if got := meter.NonHOTWrites("t000042"); got != c.notHOT {
				t.Fatalf("NonHOTWrites = %d, want %d", got, c.notHOT)
			}
			statements := meter.Statements()
			if len(statements) != 2 {
				t.Fatalf("the meter measured %d statements, want the write and the read", len(statements))
			}
			for _, measured := range statements[1].Measured {
				if measured.RowsRead != c.read {
					t.Errorf("the read's %s plan read %d entries, want %d", measured.Form, measured.RowsRead, c.read)
				}
			}
			bound := Bound{Scans: []Scan{{Index: "claims_pkey", Key: []string{"token"}, Rows: 1}}, Allowance: int64(meter.NonHOTWrites("t000042"))}
			if breaches := Breaches(t, statements[1], "claims", bound); len(breaches) != 0 {
				t.Errorf("the read breaks its bound with the write's allowance: %v", breaches)
			}
			if c.notHOT > 0 {
				bound.Allowance = 0
				if breaches := Breaches(t, statements[1], "claims", bound); len(breaches) == 0 {
					t.Error("the read passes with no allowance for the old version it read")
				}
			}
		})
	}
}

// The upsert of a new token and of an existing token, and an insert into another table whose
// subquery reads claims, each pass the search count from their cached plans: an arbiter probe of
// claims counts one search for each row the insert handles, and a probe of another table's
// arbiter counts none of claims'.
func TestEachInsertPassesTheSearchCount(t *testing.T) {
	t.Parallel()
	template := writesTemplate(t)
	for _, c := range []struct {
		name, sql   string
		args        []any
		conflicting int64
		// claimsArbiter is whether the insert is into claims, whose arbiter is claims_pkey.
		claimsArbiter bool
	}{
		{name: "a new token", sql: upsert, args: []any{"t900000", "p", "T-new", "I-new", "idle"}, claimsArbiter: true},
		{name: "an existing token", sql: upsert, args: []any{"t000042", "p", "T-2", "I-8", "working"}, conflicting: 1, claimsArbiter: true},
		{name: "a decline", sql: "insert into declines (issue) select issue from claims where token = $1 on conflict (issue) do nothing", args: []any{"t000042"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			meter := New(t, "claims", WritesOn(writesOn(template)))
			pool := onePool(t, Copy(t, template), nil)
			inTx(t, pool, meter, func(tx pgx.Tx) { exec(t, tx, c.sql, c.args...) })
			statement := onlyStatement(t, meter)
			for _, measured := range statement.Measured {
				if c.claimsArbiter {
					if arbiters := ConflictArbiters(t, measured.Plan); len(arbiters) != 1 || arbiters[0] != "claims_pkey" {
						t.Errorf("the %s plan's arbiters = %v, want claims_pkey", measured.Form, arbiters)
					}
					if got := ConflictingTuples(t, measured.Plan); got != c.conflicting {
						t.Errorf("the %s plan's conflicting tuples = %d, want %d", measured.Form, got, c.conflicting)
					}
					if measured.RowsRead != c.conflicting {
						t.Errorf("the %s plan read %d entries, want %d", measured.Form, measured.RowsRead, c.conflicting)
					}
				}
			}
		})
	}
}

const parallelIndexSettings = "set local debug_parallel_query = on; set local enable_seqscan = off; " +
	"set local enable_bitmapscan = off; set local enable_indexonlyscan = off"

// workerPool is held by each test whose statements PostgreSQL runs with parallel workers, from
// before its first transaction to its end: those tests take turns. Every client of the server
// draws its workers from one pool of max_worker_processes, 8 on the test servers, less the slot
// the logical replication launcher holds: 7. The six tests and subtests that hold it plan 1, 2, 2,
// 2, 1 and 1 workers for their statements, 9 when all of them run at once, and PostgreSQL launches
// no worker for a statement that asks while no background worker slot is free, so that test's
// assertion of a launched worker would fail though nothing it tests is wrong. One at a time, they
// ask for at most 2.
var workerPool sync.Mutex

// holdTheWorkerPool holds workerPool until t ends.
func holdTheWorkerPool(t *testing.T) {
	t.Helper()
	workerPool.Lock()
	t.Cleanup(workerPool.Unlock)
}

// A parallel index scan whose one worker runs the whole plan passes the search count with the
// worker's search taken from the shared statistics, where the leader's own counter does not move.
func TestAWorkersSearchIsCountedFromTheSharedStatistics(t *testing.T) {
	t.Parallel()
	meter := New(t, "claims")
	pool := onePool(t, Copy(t, pointTemplate(t)), nil)
	holdTheWorkerPool(t)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		exec(t, tx, parallelIndexSettings)
		query(t, tx, "select count(state) from claims where project = $1", "p")
	})
	for _, measured := range onlyStatement(t, meter).Measured {
		if measured.Workers != 1 || !measured.Isolated {
			t.Fatalf("the %s plan launched %d workers, isolated %t; want one worker under the lock", measured.Form, measured.Workers, measured.Isolated)
		}
		if measured.LeaderRowsRead != 0 || measured.RowsRead != 20000 {
			t.Errorf("the %s plan read %d rows, %d of them in the leader; want 20,000, none in the leader", measured.Form, measured.RowsRead, measured.LeaderRowsRead)
		}
	}
}

// A cached plan made invalid between its plan-only run and its measured run is planned again: a
// read past the last token, whose new planning probes the index's end, fails the search count,
// and a primary-key lookup, whose new planning reads no row, gives the counts of its reused plan.
func TestARunPlannedAgainFailsOnlyWhereItsPlanningReadClaims(t *testing.T) {
	t.Parallel()
	template := pointTemplate(t)
	invalidate := func(ctx context.Context, q queryer) {
		if _, err := q.Exec(ctx, "create index pgplan_invalidate on claims (state)"); err != nil {
			t.Errorf("create the index that invalidates the plan: %v", err)
		}
	}
	t.Run("past the last token", func(t *testing.T) {
		t.Parallel()
		recorded := &recording{TB: t}
		meter := New(recorded, "claims")
		meter.afterCacheFilled = invalidate
		pool := onePool(t, Copy(t, template), nil)
		inTx(t, pool, meter, func(tx pgx.Tx) { query(t, tx, "select token from claims where token > $1", "t999990") })
		if failures := recorded.all(); !strings.Contains(failures, "planned it again") {
			t.Fatalf("a run planned again with a probe of the index's end passed: %q", failures)
		}
	})
	t.Run("a primary-key lookup", func(t *testing.T) {
		t.Parallel()
		recorded := &recording{TB: t}
		meter := New(recorded, "claims")
		meter.afterCacheFilled = invalidate
		pool := onePool(t, Copy(t, template), nil)
		inTx(t, pool, meter, func(tx pgx.Tx) { query(t, tx, "select state from claims where token = $1", "t000042") })
		if failures := recorded.all(); failures != "" {
			t.Fatalf("a lookup planned again with no read of claims failed: %s", failures)
		}
		for _, measured := range onlyStatement(t, meter).Measured {
			if measured.RowsRead != 1 || measured.HeapRowsFetched != 1 {
				t.Errorf("the %s plan read %d and fetched %d, want 1 and 1", measured.Form, measured.RowsRead, measured.HeapRowsFetched)
			}
		}
	})
}

const parallelSettings = "set local parallel_setup_cost = 0; set local parallel_tuple_cost = 0; " +
	"set local min_parallel_table_scan_size = 0; set local max_parallel_workers_per_gather = 1; " +
	"set local enable_indexscan = off; set local enable_indexonlyscan = off; set local enable_bitmapscan = off"

// workersAloneSettings keep the leader out of the scan (parallel_leader_participation off) and plan
// two workers, so the plan stays parallel without the leader's share: on a busy runner a leader
// that scans can read every block before its worker starts, and a count of the workers' rows would
// then count none.
const workersAloneSettings = "set local parallel_leader_participation = off; set local max_parallel_workers_per_gather = 2"

// Each parallel statement is named by ParallelNodes and counts its worker's rows, which the
// leader's own counter does not hold.
func TestAParallelStatementCountsItsWorkersRows(t *testing.T) {
	t.Parallel()
	template := pointTemplate(t)
	for _, c := range []struct{ sql, gather string }{
		{"select count(*) from claims where project = $1", "Gather"},
		{"select token from claims where project = $1 order by tree", "Gather Merge"},
	} {
		t.Run(c.gather, func(t *testing.T) {
			t.Parallel()
			meter := New(t, "claims")
			pool := onePool(t, Copy(t, template), nil)
			holdTheWorkerPool(t)
			inTx(t, pool, meter, func(tx pgx.Tx) {
				exec(t, tx, parallelSettings)
				exec(t, tx, workersAloneSettings)
				query(t, tx, c.sql, "p")
			})
			for _, measured := range onlyStatement(t, meter).Measured {
				gathers := ParallelNodes(t, measured.Plan)
				if len(gathers) != 1 || gathers[0].Type != c.gather || gathers[0].WorkersLaunched < 1 {
					t.Fatalf("the %s plan's parallel nodes = %v, want one %s with a worker", measured.Form, gathers, c.gather)
				}
				if measured.RowsRead != 20000 || measured.LeaderRowsRead >= 20000 {
					t.Errorf("the %s plan read %d rows, %d in the leader; want the table's 20,000, fewer in the leader", measured.Form, measured.RowsRead, measured.LeaderRowsRead)
				}
			}
		})
	}
}

// A recorded parallel statement measured again with no workers plans and runs serially in both
// forms. The setting ends with that measurement's transaction on the same traced connection.
func TestMeasureWithKeepsPlannerSettingsInItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	meter := New(t, "claims")
	pool := onePool(t, Copy(t, pointTemplate(t)), meter)
	holdTheWorkerPool(t)
	// These session settings make the ordinary measurements parallel. MeasureWith must override
	// the worker limit only for its own transaction, not for the next use of this connection.
	if _, err := pool.Exec(ctx, `set parallel_setup_cost = 0; set parallel_tuple_cost = 0;
		set min_parallel_table_scan_size = 0; set max_parallel_workers_per_gather = 2;
		set enable_indexscan = off; set enable_indexonlyscan = off; set enable_bitmapscan = off`); err != nil {
		t.Fatal(err)
	}
	var before string
	var pid uint32
	if err := pool.QueryRow(ctx, "select current_setting('max_parallel_workers_per_gather'), pg_backend_pid()").Scan(&before, &pid); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, "select count(*) from claims where project = $1", "p").Scan(&count); err != nil {
		t.Fatal(err)
	}
	statement := onlyStatement(t, meter)
	for _, measured := range statement.Measured {
		if measured.Workers < 1 {
			t.Fatalf("the ordinary %s plan launched %d workers, want at least one:\n%s",
				measured.Form, measured.Workers, Outline(t, measured.Plan))
		}
	}
	for _, form := range []Form{Generic, Custom} {
		measured, err := meter.MeasureWith(ctx, pool, statement, form, map[string]string{"max_parallel_workers_per_gather": "0"})
		if err != nil {
			t.Fatalf("measure the %s plan with no workers: %v", form, err)
		}
		if measured.Workers != 0 || len(ParallelNodes(t, measured.Plan)) != 0 {
			t.Errorf("the %s plan measured with no workers launched %d and still has parallel nodes:\n%s",
				form, measured.Workers, Outline(t, measured.Plan))
		}
		if measured.Form != form || measured.RowsRead != int64(count) {
			t.Errorf("the %s measurement reports form %s and %d rows, want %s and %d",
				form, measured.Form, measured.RowsRead, form, count)
		}
		var after string
		var afterPID uint32
		if err := pool.QueryRow(ctx, "select current_setting('max_parallel_workers_per_gather'), pg_backend_pid()").Scan(&after, &afterPID); err != nil {
			t.Fatal(err)
		}
		if afterPID != pid {
			t.Fatalf("the pool replaced backend %d with %d, so it cannot show whether the setting leaked", pid, afterPID)
		}
		if after != before {
			t.Errorf("after the %s measurement, max_parallel_workers_per_gather = %s, want its earlier %s on backend %d",
				form, after, before, pid)
		}
	}
	if got := onlyStatement(t, meter); got != statement {
		t.Error("MeasureWith replaced the recorded statement")
	}
}

// Under forced parallel plans (zero parallel costs and debug_parallel_query) the Meter's own
// statements ask for no parallel worker: a statement PostgreSQL never runs in parallel (it calls
// set_config, which is parallel unsafe) is measured, and the database's count of the workers its
// executions asked for stays 0, where each read of the counters, of the relation's indexes, of a
// value as its literal and of the transaction's own settings asks for some unless it runs
// serially. PostgreSQL adds a backend's count to the database's when the backend next goes idle
// after pg_stat_force_next_flush.
func TestTheMetersOwnStatementsAskForNoParallelWorker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	meter := New(t, "claims")
	pool := onePool(t, Copy(t, pointTemplate(t)), nil)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		exec(t, tx, parallelSettings+"; "+workersAloneSettings+"; set local debug_parallel_query = on")
		query(t, tx, "select token from claims where token = $1 and set_config('pgplan.probe', 'on', true) = 'on'", "t000042")
	})
	for _, measured := range onlyStatement(t, meter).Measured {
		if measured.Workers != 0 || len(ParallelNodes(t, measured.Plan)) != 0 {
			t.Fatalf("the %s plan of a statement PostgreSQL never runs in parallel launched %d workers:\n%s",
				measured.Form, measured.Workers, Outline(t, measured.Plan))
		}
	}
	if _, err := pool.Exec(ctx, "select pg_stat_force_next_flush()"); err != nil {
		t.Fatal(err)
	}
	var asked, launched int64
	if err := pool.QueryRow(ctx, "select parallel_workers_to_launch, parallel_workers_launched from pg_stat_database where datname = current_database()").Scan(&asked, &launched); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || launched != 0 {
		t.Errorf("the Meter's own statements asked for %d parallel workers and PostgreSQL launched %d, want none", asked, launched)
	}
}

// A backend that connects once the first sample is read cannot read claims until the measurement
// ends, so its read adds nothing to the counts; a backend that read claims before and is still
// connected makes a parallel measurement fail, naming it.
func TestAnotherBackendCannotMoveAParallelMeasurement(t *testing.T) {
	t.Parallel()
	template := pointTemplate(t)
	t.Run("one that connects after the first sample", func(t *testing.T) {
		t.Parallel()
		dsn := Copy(t, template)
		meter := New(t, "claims")
		var done sync.WaitGroup
		calls := 0
		meter.betweenSamples = func(ctx context.Context) {
			// The custom form is measured last, and the other backend waits for the lock until that
			// measurement's savepoint rolls back, so no measurement's check of the connected
			// backends sees it.
			if calls++; calls != 2 {
				return
			}
			done.Go(func() {
				other, err := pgx.Connect(context.Background(), plainURL(t, dsn))
				if err != nil {
					t.Errorf("connect the other backend: %v", err)
					return
				}
				defer other.Close(context.Background())
				var n int
				if err := other.QueryRow(context.Background(), "select count(*) from claims").Scan(&n); err != nil {
					t.Errorf("the other backend's read: %v", err)
				}
			})
		}
		pool := onePool(t, dsn, nil)
		holdTheWorkerPool(t)
		inTx(t, pool, meter, func(tx pgx.Tx) {
			exec(t, tx, parallelSettings)
			query(t, tx, "select count(*) from claims where project = $1", "p")
		})
		done.Wait()
		for _, measured := range onlyStatement(t, meter).Measured {
			if measured.RowsRead != 20000 {
				t.Errorf("the %s plan read %d rows, want 20,000: the other backend's read moved the counts", measured.Form, measured.RowsRead)
			}
		}
	})
	t.Run("one that read before and is still connected", func(t *testing.T) {
		t.Parallel()
		dsn := Copy(t, template)
		ctx := context.Background()
		other, err := pgx.Connect(ctx, plainURL(t, dsn))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Close(context.Background()) })
		var n int
		if err := other.QueryRow(ctx, "select count(*) from claims").Scan(&n); err != nil {
			t.Fatal(err)
		}
		pid := other.PgConn().PID()
		recorded := &recording{TB: t}
		meter := New(recorded, "claims")
		pool := onePool(t, dsn, nil)
		holdTheWorkerPool(t)
		inTx(t, pool, meter, func(tx pgx.Tx) {
			exec(t, tx, parallelSettings)
			query(t, tx, "select count(*) from claims where project = $1", "p")
		})
		if failures := recorded.all(); !strings.Contains(failures, fmt.Sprint(pid)) {
			t.Fatalf("a parallel measurement beside a connected backend %d did not fail naming it: %q", pid, failures)
		}
	})
}

// VACUUM (ANALYZE), ANALYZE and VACUUM (FREEZE, INDEX_CLEANUP ON) of claims, each run from another
// backend that then disconnects, each after a delete and a non-HOT update left dead rows and dead
// index entries for it, leave the shared counters the Meter reads (countersSQL) as they were,
// while one read of claims from another backend moves them. otherBackends leaves autovacuum
// workers out on this ground, so a PostgreSQL whose vacuum or analyze moves them fails here.
func TestVacuumAndAnalyzeMoveNoCounterTheMeterReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := Copy(t, pointTemplate(t))
	pool := onePool(t, dsn, nil)
	// fromAnotherBackend runs sql on a connection of its own, closes it, and waits until its
	// backend has left pg_stat_activity: a backend writes its counts to the shared statistics as
	// it exits, before it leaves pg_stat_activity.
	fromAnotherBackend := func(sql string) {
		t.Helper()
		other, err := pgx.Connect(ctx, plainURL(t, dsn))
		if err != nil {
			t.Fatalf("connect the other backend: %v", err)
		}
		pid := other.PgConn().PID()
		if _, err := other.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if err := other.Close(ctx); err != nil {
			t.Fatalf("close the other backend: %v", err)
		}
		testwait.Eventually(t, fmt.Sprintf("backend %d to leave pg_stat_activity", pid), func() bool {
			var connected bool
			if err := pool.QueryRow(ctx, "select exists (select from pg_stat_activity where pid = $1)", pid).Scan(&connected); err != nil {
				t.Fatal(err)
			}
			return !connected
		})
	}
	// shared is the relation's shared rows read, heap rows fetched and index searches.
	shared := func() [3]int64 {
		t.Helper()
		c, err := sample(ctx, pool, "claims")
		if err != nil {
			t.Fatal(err)
		}
		return [3]int64{c.sharedReturned, c.sharedFetched, c.sharedSearches}
	}
	for _, maintenance := range []string{"vacuum (analyze) claims", "analyze claims", "vacuum (freeze, index_cleanup on) claims"} {
		fromAnotherBackend(`delete from claims where token in (select token from claims order by token limit 1000);
			update claims set tree = tree || '.' where token in (select token from claims order by token desc limit 1000)`)
		before := shared()
		fromAnotherBackend(maintenance)
		if after := shared(); after != before {
			t.Errorf("%s from another backend moved the shared rows read, heap rows fetched and index searches of claims from %v to %v",
				maintenance, before, after)
		}
	}
	before := shared()
	fromAnotherBackend("select count(*) from claims where project = 'p'")
	if after := shared(); after == before {
		t.Fatalf("a read of claims from another backend left the shared counters at %v: this test cannot see a backend's counts", after)
	}
}

// plainURL is dsn, a URL Copy answers, without the pool keys pgx.Connect refuses.
func plainURL(t *testing.T, dsn string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the copy's URL does not parse")
	}
	plain, err := testdb.DatabaseURL(os.Getenv("LEGION_TEST_PG_DSN"), strings.TrimPrefix(parsed.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	return plain
}
