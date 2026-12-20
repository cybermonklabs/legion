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

func pointTemplate(t *testing.T) string {
	t.Helper()
	return liveTemplate(t, `insert into claims (token, project, tree, issue, state)
		select 't' || lpad(g::text, 6, '0'), 'p', 'T-' || (g / 20), 'I-' || (g / 5), 'idle' from generate_series(1, 20000) g`)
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

// workerPool is held by each test whose statements PostgreSQL runs with parallel workers, from
// before its first transaction to its end: those tests take turns. Every client of the server
// draws its workers from one pool of max_worker_processes, 8 on the test servers, less the slot
// the logical replication launcher holds: 7, and PostgreSQL launches no worker for a statement
// that asks while no background worker slot is free, so a parallel measurement beside others can
// run with no worker though nothing it tests is wrong.
var workerPool sync.Mutex

// holdTheWorkerPool holds workerPool until t ends.
func holdTheWorkerPool(t *testing.T) {
	t.Helper()
	workerPool.Lock()
	t.Cleanup(workerPool.Unlock)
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
