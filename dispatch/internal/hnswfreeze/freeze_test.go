package hnswfreeze

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/horizontest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
)

func TestMain(m *testing.M) { storetest.SetDefaultParallel(); os.Exit(storetest.Main(m)) }

func TestAnOrphanVacuumBackendExcludesTheNextPass(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{`create table freeze_guard (embedding vector(3)) with (autovacuum_enabled=false)`, `insert into freeze_guard values ('[1,0,0]')`, `create index on freeze_guard using hnsw (embedding vector_cosine_ops)`} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(ctx, `select pg_advisory_lock($1,0)`, advisorystore.HNSWFreezeWorkNamespace); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	if !strings.Contains(output.String(), "HNSW freeze work lock held; skipping pass") || strings.Contains(output.String(), "outcome=") || w.inventoried {
		t.Fatalf("orphan work lock was not a nonblocking skip: %s", output.String())
	}
	if _, err = conn.Exec(ctx, `select pg_advisory_unlock($1,0)`, advisorystore.HNSWFreezeWorkNamespace); err != nil {
		t.Fatal(err)
	}
	w.Pass(ctx)
	if !w.inventoried || !strings.Contains(output.String(), "outcome=done") {
		t.Fatalf("next ordinary pass did not run: %s", output.String())
	}
}

func TestACutShortFirstPassStillLogsEveryRunLineAndItsInventory(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, name := range []string{"cut_short", "later_past"} {
		for _, sql := range []string{
			`create table ` + name + ` (embedding vector(3)) with (autovacuum_enabled=false)`,
			`insert into ` + name + ` values ('[1,0,0]')`,
			`create index on ` + name + ` using hnsw (embedding vector_cosine_ops)`,
		} {
			if _, err := db.Pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := db.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c
		join pg_namespace n on n.oid=c.relnamespace
		where c.relkind in ('r', 'm') and c.relpersistence <> 't' and age(c.relfrozenxid) > 1 and exists(select from pg_index i join pg_class idx on idx.oid=i.indexrelid
			join pg_am a on a.oid=idx.relam where i.indrelid=c.oid and a.amname='hnsw')
		order by n.nspname, c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	past, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(past) < 2 || past[0] != "public.cut_short" || !slices.Contains(past, "public.later_past") {
		t.Fatalf("the fixture must put cut_short first and later_past after it, past the threshold: %v", past)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `lock table cut_short in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	pass, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan struct{})
	go func() { w.Pass(pass); close(ended) }()
	testwait.Until(t, "the first pass's VACUUM queued on cut_short", func() (string, bool) {
		var queued bool
		if err := db.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity a join pg_locks l on l.pid=a.pid
			where a.datname=current_database() and a.application_name=$1
			and l.relation='cut_short'::regclass and not l.granted)`, store.IndexBuildApplication).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("queued=%t", queued), queued
	})
	cancel()
	<-ended
	first := output.String()
	var runs []string
	inventoryAfterRuns := false
	for _, line := range dispatchlog.ServerLinesEitherForm(first) {
		switch line.Message {
		case "dispatch: HNSW freeze":
			table, _ := line.Field("table")
			if outcome, _ := line.Field("outcome"); outcome != "error" {
				t.Fatalf("the cut-short pass logged a run that did not fail on its ended context:\n%s", first)
			}
			if errText, _ := line.Field("error"); !strings.HasSuffix(errText, "context canceled") {
				t.Fatalf("a run after the cut must name the shutdown's error, got %q:\n%s", errText, first)
			}
			runs = append(runs, table)
		case "dispatch: HNSW freeze inventory":
			inventoryAfterRuns = len(runs) == len(past)
		}
	}
	if !slices.Equal(runs, past) {
		t.Fatalf("the cut-short pass logged run lines for %v, want one for each table past the threshold %v:\n%s", runs, past, first)
	}
	if !inventoryAfterRuns {
		t.Fatalf("the first pass read the catalog, was cut short and logged no inventory after its run lines:\n%s", first)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the cut-short pass's backend to end", func() (string, bool) {
		var left int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname=current_database() and application_name in ($1, $2)`, ApplicationName, store.IndexBuildApplication).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("freeze sessions left=%d", left), left == 0
	})
	w.Pass(ctx)
	ran := false
	for line := range strings.Lines(output.String()[len(first):]) {
		ran = ran || (strings.Contains(line, `msg="dispatch: HNSW freeze" `) && strings.Contains(line, "outcome=done"))
	}
	if !ran {
		t.Fatalf("the second pass completed no run, so it did not reach the inventory block:\n%s", output.String()[len(first):])
	}
	if got := strings.Count(output.String(), `msg="dispatch: HNSW freeze inventory"`); got != 1 {
		t.Fatalf("want one inventory line across both passes, got %d:\n%s", got, output.String())
	}
}

func TestVacuumRestoresItsTimeoutsAfterSuccessAndServerError(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, sql := range []string{`create table timeout_heap (id int)`, `set lock_timeout='7s'`, `set statement_timeout='11s'`, `set transaction_timeout='13s'`} {
		if _, err = conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var oid uint32
	if err = conn.QueryRow(ctx, `select 'timeout_heap'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"timeout_heap", "missing_heap"} {
		_, err = vacuum(ctx, conn, table{Schema: "public", Name: name, OID: oid}, LockTimeout)
		if (name == "missing_heap") != (err != nil) {
			t.Fatalf("vacuum %s: %v", name, err)
		}
		var lock, statement, transaction string
		if err = conn.QueryRow(ctx, `select current_setting('lock_timeout'),current_setting('statement_timeout'),current_setting('transaction_timeout')`).Scan(&lock, &statement, &transaction); err != nil {
			t.Fatal(err)
		}
		if lock != "7s" || statement != "11s" || transaction != "13s" {
			t.Fatalf("after %s: lock=%s statement=%s transaction=%s", name, lock, statement, transaction)
		}
	}
}

// failNthTracer fails statement n (from 0) of the statements sent while it is armed, before the
// statement reaches the server: its TraceQueryStart hands pgx a context that is already canceled,
// and pgx refuses such a statement and keeps the connection open. The caller's own context stays
// live.
type failNthTracer struct {
	armed  bool
	n      int
	sent   int
	failed string
}

func (f *failNthTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.armed {
		return ctx
	}
	f.sent++
	if f.sent-1 != f.n {
		return ctx
	}
	f.failed = data.SQL
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	return canceled
}

func (*failNthTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestVacuumLeavesAnOpenSessionsTimeoutsAsItFoundThemWhicheverStatementFails fails one statement of a
// vacuum call per run, each statement in turn, before it reaches the server and with the caller's
// own context still live. Whichever fails, vacuum returns an error, and a connection it leaves open
// holds the lock_timeout, statement_timeout and transaction_timeout it had before the call: Pass
// sends its next statements on that connection, and a session left with statement_timeout 0 would
// run them without a limit.
func TestVacuumLeavesAnOpenSessionsTimeoutsAsItFoundThemWhicheverStatementFails(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(ctx, `create table failed_statement_heap (id int)`); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err := db.Pool.QueryRow(ctx, `select 'failed_statement_heap'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	target := table{Schema: "public", Name: "failed_statement_heap", OID: oid}
	var failed []string
	for n := 0; ; n++ {
		tracer := &failNthTracer{n: n}
		config := db.Pool.Config().ConnConfig
		config.Tracer = tracer
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		for _, sql := range []string{`set lock_timeout='7s'`, `set statement_timeout='11s'`, `set transaction_timeout='13s'`} {
			if _, err = conn.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		tracer.armed = true
		_, err = vacuum(ctx, conn, target, LockTimeout)
		tracer.armed = false
		if tracer.failed == "" {
			conn.Close(context.Background())
			if err != nil {
				t.Fatalf("a vacuum call that sent %d statements, none failed, returned %v", tracer.sent, err)
			}
			break
		}
		statement := strings.Join(strings.Fields(tracer.failed), " ")
		failed = append(failed, statement)
		if err == nil {
			t.Errorf("statement %d of the vacuum call (%s) failed, and vacuum returned no error", n, statement)
		}
		if !conn.IsClosed() {
			var lock, statementTimeout, transaction string
			if err = conn.QueryRow(ctx, `select current_setting('lock_timeout'),current_setting('statement_timeout'),current_setting('transaction_timeout')`).Scan(&lock, &statementTimeout, &transaction); err != nil {
				t.Fatal(err)
			}
			if lock != "7s" || statementTimeout != "11s" || transaction != "13s" {
				t.Errorf("statement %d of the vacuum call (%s) failed, and vacuum left its connection open with lock_timeout=%s statement_timeout=%s transaction_timeout=%s, want 7s, 11s and 13s",
					n, statement, lock, statementTimeout, transaction)
			}
		}
		conn.Close(context.Background())
	}
	// A loop that failed no statement of the window this case judges proves nothing: the failed
	// statements must include the one that sets the timeouts and the VACUUM.
	var setsTimeouts, vacuums bool
	for _, statement := range failed {
		setsTimeouts = setsTimeouts || strings.Contains(statement, "set_config('lock_timeout', $1, false)")
		vacuums = vacuums || strings.HasPrefix(statement, "VACUUM ")
	}
	if !setsTimeouts || !vacuums {
		t.Fatalf("the vacuum calls failed %d statements, %q, which do not include both the one that sets lock_timeout and the VACUUM", len(failed), failed)
	}
}

// TestTheFreezesLockTimeoutIsThirtySecondsUnlessATestShortensIt holds the wait a deployment makes:
// a worker no test configures sends PostgreSQL a 30-second lock_timeout, a worker whose LockWait a
// test set sends that wait in its place, and the VACUUM leaves the heap when the wait passes.
// cmd/dispatch's TestHNSWFreezeLeavesWraparoundAutovacuumAndRetriesLater (case d) sets LockWait to
// 5 s through DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT, so this case is what keeps the 30 seconds.
func TestTheFreezesLockTimeoutIsThirtySecondsUnlessATestShortensIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, wiring := range []struct {
		worker Worker
		want   time.Duration
	}{
		{Worker{}, 30 * time.Second},
		{Worker{LockWait: 5 * time.Second}, 5 * time.Second},
	} {
		worker := wiring.worker
		sent := lockTimeoutSetting(worker.lockTimeout())
		var applied string
		if err = conn.QueryRow(ctx, `select set_config('lock_timeout', $1, false)`, sent).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		read, parse := time.ParseDuration(applied)
		if parse != nil || read != wiring.want {
			t.Errorf("a worker with LockWait %s sends lock_timeout %q, which this server reads as %q (%v), want %s",
				worker.LockWait, sent, applied, parse, wiring.want)
		}
	}
	const wait = 300 * time.Millisecond
	if _, err = db.Pool.Exec(ctx, `create table freeze_lock_wait (id int) with (autovacuum_enabled=false)`); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err = conn.QueryRow(ctx, `select 'freeze_lock_wait'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	if _, err = holder.Exec(ctx, `begin; lock table freeze_lock_wait in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = vacuum(ctx, conn, table{Schema: "public", Name: "freeze_lock_wait", OID: oid}, wait)
	waited := time.Since(started)
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("a VACUUM behind another session's SHARE UPDATE EXCLUSIVE lock, with a %s wait, ended after %s with %v, want SQLSTATE %s",
			wait, waited, err, pgerrcode.LockNotAvailable)
	}
	if waited < wait || waited > 2300*time.Millisecond {
		t.Errorf("that VACUUM left the heap after %s, want at least its %s wait and at most 2.3s", waited, wait)
	}
	if _, err = holder.Exec(ctx, `commit`); err != nil {
		t.Fatal(err)
	}
}

func TestAVacuumOutlivesADatabaseTransactionTimeout(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table slow_lock (embedding vector(3)) with (autovacuum_enabled=false)`,
		`insert into slow_lock values ('[1,0,0]')`,
		`create index on slow_lock using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	var supported *string
	if err = holder.QueryRow(ctx, `select current_setting('transaction_timeout', true)`).Scan(&supported); err != nil {
		t.Fatal(err)
	}
	if supported == nil {
		t.Fatal("this server has no transaction_timeout; Dispatch requires PostgreSQL 17 or later")
	}
	name := db.Pool.Config().ConnConfig.Database
	if _, err = holder.Exec(ctx, `set transaction_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err = holder.Exec(ctx, `alter database `+pgx.Identifier{name}.Sanitize()+` set transaction_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	probe, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	var inherited string
	err = probe.QueryRow(ctx, `select current_setting('transaction_timeout')`).Scan(&inherited)
	probe.Close(context.Background())
	if err != nil || inherited != "1s" {
		t.Fatalf("a new session's transaction_timeout is %q (%v), want the database's 1s", inherited, err)
	}
	if _, err = holder.Exec(ctx, `begin; lock table slow_lock in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	ended := make(chan struct{})
	go func() { w.Pass(ctx); close(ended) }()
	testwait.Until(t, "the VACUUM of slow_lock waiting twice the transaction_timeout, or the pass ending", func() (string, bool) {
		select {
		case <-ended:
			return "the pass ended", true
		default:
		}
		var waited float64
		if err := db.Pool.QueryRow(ctx, `select coalesce(max(extract(epoch from clock_timestamp() - a.query_start)), 0)::float8
			from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $1
			and l.relation = 'slow_lock'::regclass and not l.granted`, store.IndexBuildApplication).Scan(&waited); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("the VACUUM has waited %.1f s", waited), waited >= 2
	})
	if _, err = holder.Exec(ctx, `commit`); err != nil {
		t.Fatal(err)
	}
	<-ended
	done := false
	for _, line := range dispatchlog.ServerLinesEitherForm(output.String()) {
		if line.Message != "dispatch: HNSW freeze" {
			continue
		}
		outcome, _ := line.Field("outcome")
		if outcome != "done" {
			t.Fatalf("a run under the database's 1 s transaction_timeout did not complete:\n%s", output.String())
		}
		table, _ := line.Field("table")
		done = done || table == "public.slow_lock"
	}
	if !done {
		t.Fatalf("no completed run for public.slow_lock:\n%s", output.String())
	}
}

func TestTheFreezeReadsPartitionsAndViewsButNoPartitionedParentOrTemporaryTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table freeze_parted (id int, embedding vector(3)) partition by list (id)`,
		`create table freeze_parted_a partition of freeze_parted for values in (1) with (autovacuum_enabled=false)`,
		`create table freeze_parted_b partition of freeze_parted for values in (2) with (autovacuum_enabled=false)`,
		`insert into freeze_parted values (1, '[1,0,0]'), (2, '[0,1,0]')`,
		`create index on freeze_parted using hnsw (embedding vector_cosine_ops)`,
		`create materialized view freeze_view as select id, embedding from freeze_parted_a`,
		`create index on freeze_view using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	other, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	for _, sql := range []string{
		`create temporary table freeze_temp (embedding vector(3))`,
		`insert into freeze_temp values ('[1,0,0]')`,
		`create index on freeze_temp using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err = other.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var temp string
	if err = other.QueryRow(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c
		join pg_namespace n on n.oid = c.relnamespace where c.oid = 'freeze_temp'::regclass`).Scan(&temp); err != nil {
		t.Fatal(err)
	}
	var parentAge int64
	var excludedWithHNSW int
	if err = db.Pool.QueryRow(ctx, `select age(relfrozenxid)::bigint from pg_class where oid = 'freeze_parted'::regclass`).Scan(&parentAge); err != nil {
		t.Fatal(err)
	}
	if err = db.Pool.QueryRow(ctx, `select count(distinct i.indrelid) from pg_index i
		join pg_class idx on idx.oid = i.indexrelid join pg_am a on a.oid = idx.relam
		join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
		where a.amname = 'hnsw' and format('%I.%I', n.nspname, c.relname) in ('public.freeze_parted', $1)`, temp).Scan(&excludedWithHNSW); err != nil {
		t.Fatal(err)
	}
	if parentAge != 2147483647 || excludedWithHNSW != 2 {
		t.Fatalf("the fixture must give the parent an age of 2147483647 (got %d) and both it and %s an HNSW index (got %d)", parentAge, temp, excludedWithHNSW)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	outcomes := map[string]string{}
	var inventory []string
	for _, line := range dispatchlog.ServerLinesEitherForm(output.String()) {
		switch line.Message {
		case "dispatch: HNSW freeze":
			table, _ := line.Field("table")
			outcomes[table], _ = line.Field("outcome")
		case "dispatch: HNSW freeze inventory":
			raw, _ := line.Field("tables")
			var listed []struct {
				Table string `json:"table"`
			}
			if err := json.Unmarshal([]byte(raw), &listed); err != nil {
				t.Fatal(err)
			}
			for _, entry := range listed {
				inventory = append(inventory, entry.Table)
			}
		}
	}
	for _, excluded := range []string{"public.freeze_parted", temp} {
		if _, ran := outcomes[excluded]; ran || slices.Contains(inventory, excluded) {
			t.Fatalf("the pass read %s, which it cannot freeze; inventory %v:\n%s", excluded, inventory, output.String())
		}
	}
	for _, heap := range []string{"public.freeze_parted_a", "public.freeze_parted_b", "public.freeze_view"} {
		if outcomes[heap] != "done" || !slices.Contains(inventory, heap) {
			t.Fatalf("the pass did not freeze and inventory %s; inventory %v:\n%s", heap, inventory, output.String())
		}
	}
	for table, outcome := range outcomes {
		if outcome != "done" {
			t.Fatalf("the run for %s did not complete:\n%s", table, output.String())
		}
	}
}

func TestFreezeQuotesIdentifiersAndCapturesTheHeapNotItsToast(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	heap := pgx.Identifier{"freeze schema", `heap "quoted"`}.Sanitize()
	for _, sql := range []string{
		`create schema "freeze schema"`,
		`create table ` + heap + ` (id int, embedding vector(3), body text) with (autovacuum_enabled=false)`,
		`insert into ` + heap + ` select i,'[1,0,0]',
			(select string_agg(md5((i*1000+j)::text), '') from generate_series(1,200)j)
			from generate_series(1,20)i`,
		`create index on ` + heap + ` using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	if strings.Contains(output.String(), "outcome=error") || !strings.Contains(output.String(), "outcome=done") || !strings.Contains(output.String(), "index_scans=0") {
		t.Fatal(output.String())
	}
	var actual string
	if err := db.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid=$1::regclass`, heap).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	found := false
	for line := range strings.Lines(output.String()) {
		name, _ := horizontest.Field(line, "table")
		if name != heap {
			continue
		}
		found = true
		raw, _ := horizontest.Field(line, "verbose")
		prefix := `finished vacuuming "` + db.Pool.Config().ConnConfig.Database + `.freeze schema.heap "quoted"": index scans: 0`
		if !strings.HasPrefix(raw, prefix) {
			t.Fatalf("wrong heap summary: %s", line)
		}
		logged, _ := horizontest.Field(line, "relfrozenxid")
		if logged != actual {
			t.Fatalf("catalog frozen xid %s differs from heap log: %s", actual, line)
		}
		if cutoff, _ := horizontest.Field(line, "cutoff"); cutoff != actual {
			t.Fatalf("catalog frozen xid %s did not reach the removable cutoff: %s", actual, line)
		}
	}
	if !found {
		t.Fatalf("no completed run for the quoted heap: %s", output.String())
	}
}

func TestAnUnchangedFreezeReportNeedsNoNewFrozenXID(t *testing.T) {
	t.Parallel()
	raw := "finished vacuuming \"db.public.heap\": index scans: 0\npages: 0 removed, 1 remain\nremovable cutoff: 785, which was 1 XIDs old when operation ended\n"
	report, err := parseReport(raw)
	if err != nil || report.cutoff != "785" || report.cutoffAge != 1 || report.reported != "" || report.scans != 0 {
		t.Fatalf("%+v, %v", report, err)
	}
	if _, err := parseReport("finished vacuuming a heap without its cutoff"); err == nil {
		t.Fatal("missing cutoff accepted")
	}
}

func TestAnEmptyCatalogLogsAnEmptyInventoryOnlyOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	rows, err := db.Pool.Query(ctx, `select n.nspname, c.relname from pg_class c
		join pg_namespace n on n.oid=c.relnamespace join pg_am a on a.oid=c.relam
		where a.amname='hnsw'`)
	if err != nil {
		t.Fatal(err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
		var schema, name string
		err := row.Scan(&schema, &name)
		return pgx.Identifier{schema, name}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range indexes {
		if _, err := db.Pool.Exec(ctx, `drop index `+index.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	// A partition of meaning_vectors with no vacuum on record gets one from the pass.
	if _, err := db.Pool.Exec(ctx, `vacuum public.meaning_vectors_default`); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	w.Pass(ctx)
	if strings.Count(output.String(), `msg="dispatch: HNSW freeze inventory"`) != 1 ||
		!strings.Contains(output.String(), "tables=[]") || strings.Contains(output.String(), "outcome=") {
		t.Fatalf("empty catalog must have one [] inventory and no vacuum run: %s", output.String())
	}
}

type vacuumEndKey struct{}

type afterVacuumTracer struct {
	onVacuumEnd func(conn *pgx.Conn)
	fired       bool
	commandTag  string
	vacErr      error
}

func (t *afterVacuumTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "VACUUM ") {
		return context.WithValue(ctx, vacuumEndKey{}, true)
	}
	return ctx
}

func (t *afterVacuumTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(vacuumEndKey{}) != true {
		return
	}
	t.vacErr = data.Err
	t.commandTag = data.CommandTag.String()
	if data.Err == nil && t.commandTag == "VACUUM" {
		t.fired = true
		t.onVacuumEnd(conn)
	}
}

func TestVacuumReturnsErrorWhenCanceledOrClosedAfterExec(t *testing.T) {
	t.Parallel()
	setupCtx := testwait.Context(t)
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(setupCtx, `create table post_exec_race (id int)`); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err := db.Pool.QueryRow(setupCtx, `select 'post_exec_race'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	target := table{Schema: "public", Name: "post_exec_race", OID: oid}

	t.Run("canceled", func(t *testing.T) {
		runCtx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		tracer := &afterVacuumTracer{onVacuumEnd: func(*pgx.Conn) { cancel() }}
		config := db.Pool.Config().ConnConfig
		config.Tracer = tracer
		conn, err := pgx.ConnectConfig(runCtx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())

		_, err = vacuum(runCtx, conn, target, LockTimeout)
		if !tracer.fired {
			t.Fatalf("VACUUM did not complete successfully before cancellation (tag: %q, trace err: %v, vacuum err: %v)", tracer.commandTag, tracer.vacErr, err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("vacuum error = %v, want context.Canceled", err)
		}
	})

	t.Run("closed", func(t *testing.T) {
		runCtx := testwait.Context(t)
		var closeErr error
		tracer := &afterVacuumTracer{onVacuumEnd: func(c *pgx.Conn) { closeErr = c.Close(context.Background()) }}
		config := db.Pool.Config().ConnConfig
		config.Tracer = tracer
		conn, err := pgx.ConnectConfig(runCtx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())

		_, err = vacuum(runCtx, conn, target, LockTimeout)
		if !tracer.fired {
			t.Fatalf("VACUUM did not complete successfully before close (tag: %q, trace err: %v, vacuum err: %v)", tracer.commandTag, tracer.vacErr, err)
		}
		if closeErr != nil {
			t.Fatalf("close connection after VACUUM: %v", closeErr)
		}
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("vacuum error = %v, want net.ErrClosed", err)
		}
	})
}
