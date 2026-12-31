package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const skippedLine = "dispatch: the size read skipped what a lock held"

// TestTheServerServesTheSizeOfEachTableAndIndex starts a server on a migrated database, reading
// the sizes each second, and reads its size series: one gauge for each table and each index of the
// schema under its folded name, a new table's at the next read, a partitioned table's summed over
// its partitions, a request answered while a read waits on a lock, a read that sizes every other
// relation while one waits out its lock timeout, and a table an ACCESS EXCLUSIVE lock holds
// skipped with no wait. A relation a read skips keeps its last size.
func TestTheServerServesTheSizeOfEachTableAndIndex(t *testing.T) {
	t.Parallel()
	caseStart := time.Now()
	started := caseStart
	phase := func(name string) {
		now := time.Now()
		t.Logf("db-size phase=%q elapsed=%v total=%v", name, now.Sub(started), now.Sub(caseStart))
		started = now
	}
	database := storetest.Open(t)
	phase("database clone")
	ctx := testwait.Context(t)
	_, natsURL := testnats.Start(t)
	phase("NATS startup")
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, Env: map[string]string{"DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"},
	})
	process.waitHealthy(t)
	phase("Dispatch startup and health")

	awaitSchemaSizes(t, ctx, process, database)
	phase("complete initial schema read")

	execSQL(t, ctx, database, `create table sizes_probe (id bigint primary key); create table sizes_grow (id bigint)`)
	served := awaitSchemaSizes(t, ctx, process, database)
	probeBytes := requireServedSize(t, ctx, database, served, "sizes_probe", `pg_total_relation_size('sizes_probe')`)
	if got, want := served.indexes["sizes_probe_pkey"], queryBytes(t, ctx, database, `pg_relation_size('sizes_probe_pkey')`); got != want {
		t.Errorf("%s{index=\"sizes_probe_pkey\"} = %d, want pg_relation_size's %d", store.DBIndexBytesMetric, got, want)
	}
	phase("new table and index read")

	execSQL(t, ctx, database, `
		create table sizes_parts (k text, id bigint) partition by list (k);
		create table sizes_parts_a partition of sizes_parts for values in ('a');
		create table sizes_parts_b partition of sizes_parts for values in ('b');
		create index sizes_parts_id on sizes_parts (id);
		create index sizes_parts_a_extra on sizes_parts_a (k);
		create index sizes_parts_b_extra on sizes_parts_b (k);
		insert into sizes_parts select 'a', n from generate_series(1, 500) n;
		insert into sizes_parts select 'b', n from generate_series(1, 300) n`)
	served = awaitSchemaSizes(t, ctx, process, database, "sizes_parts_btree")
	for _, size := range []struct {
		series, label string
		got           int64
		want          string
	}{
		{store.DBTableBytesMetric, `table="sizes_parts"`, served.tables["sizes_parts"], `(select sum(pg_total_relation_size(relid))::bigint from pg_partition_tree('sizes_parts'))`},
		{store.DBIndexBytesMetric, `index="sizes_parts_id"`, served.indexes["sizes_parts_id"], `(select sum(pg_relation_size(relid))::bigint from pg_partition_tree('sizes_parts_id'))`},
		{store.DBIndexBytesMetric, `index="sizes_parts_btree"`, served.indexes["sizes_parts_btree"], `pg_relation_size('sizes_parts_a_extra') + pg_relation_size('sizes_parts_b_extra')`},
	} {
		if want := queryBytes(t, ctx, database, size.want); size.got != want || want == 0 {
			t.Errorf("%s{%s} = %d, want the sum over the partitions, %d", size.series, size.label, size.got, want)
		}
	}
	phase("partitioned table and indexes read")

	reader := lockHolder(t, ctx, database)
	if _, err := reader.Exec(ctx, `lock table sizes_probe in access share mode`); err != nil {
		t.Fatal(err)
	}
	exclusive := lockHolder(t, ctx, database)
	granted := askForAccessExclusive(ctx, exclusive, "sizes_probe")
	phase("queue locks")
	testwait.Until(t, "a size statement waiting on the lock asked for on sizes_probe", func() (string, bool) {
		waiting, err := sizeStatementsWaiting(ctx, database)
		return fmt.Sprintf("%d size statements waiting on a lock (%v)", waiting, err), err == nil && waiting > 0
	})
	phase("size read joins lock wait")
	process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if waiting, err := sizeStatementsWaiting(ctx, database); err != nil || waiting == 0 {
		t.Errorf("after the request answered, %d size statements waited on the lock (%v): the request was not answered while a read was held", waiting, err)
	}
	phase("project response while size read is blocked")
	execSQL(t, ctx, database, `insert into sizes_grow select n from generate_series(1, 500) n`)
	served = awaitReadAfter(t, ctx, process, database)
	requireServedSize(t, ctx, database, served, "sizes_grow", `pg_total_relation_size('sizes_grow')`)
	if got := served.tables["sizes_probe"]; got != probeBytes {
		t.Errorf("with sizes_probe's statement held, %s{table=\"sizes_probe\"} = %d, want its last read's %d", store.DBTableBytesMetric, got, probeBytes)
	}
	phase("other relation measured while lock remains")

	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-granted; err != nil {
		t.Fatalf("lock sizes_probe in access exclusive mode: %v", err)
	}
	phase("exclusive lock granted")
	skips := len(process.logLines(skippedLine))
	testwait.Until(t, "two size reads that skip sizes_probe", func() (int, bool) {
		lines := process.logLines(skippedLine)
		return len(lines), len(lines) >= skips+2 && strings.Contains(lines[len(lines)-1], "table sizes_probe")
	})
	phase("two later reads skip the held table")
	if waiting, err := sizeStatementsWaiting(ctx, database); err != nil || waiting > 0 {
		t.Errorf("with the ACCESS EXCLUSIVE lock granted, %d size statements wait on a lock (%v), want none", waiting, err)
	}
	if got := scrapeSizes(t, ctx, process).tables["sizes_probe"]; got != probeBytes {
		t.Errorf("with sizes_probe skipped, %s{table=\"sizes_probe\"} = %d, want its last read's %d", store.DBTableBytesMetric, got, probeBytes)
	}
	if err := exclusive.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	phase("last size still present and lock released")
}

func TestAStartSizeReadALockQueueHoldsIsReadAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	execSQL(t, ctx, database, `create table sizes_held (id bigint primary key)`)
	reader := lockHolder(t, ctx, database)
	if _, err := reader.Exec(ctx, `lock table sizes_held in access share mode`); err != nil {
		t.Fatal(err)
	}
	exclusive := lockHolder(t, ctx, database)
	granted := askForAccessExclusive(ctx, exclusive, "sizes_held")
	testwait.Eventually(t, "the ACCESS EXCLUSIVE asked for on sizes_held to wait", func() bool {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where relation = 'sizes_held'::regclass and mode = 'AccessExclusiveLock' and not granted`).Scan(&waiting); err != nil {
			t.Fatalf("read the ACCESS EXCLUSIVE lock queue: %v", err)
		}
		return waiting > 0
	})
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_TEST_DB_SIZE_RETRY": "1s"},
	})
	process.waitHealthy(t)
	testwait.Eventually(t, "the start read to skip sizes_held", func() bool {
		return len(process.logLines(skippedLine, "table sizes_held")) > 0
	})
	served := scrapeSizes(t, ctx, process)
	if _, ok := served.tables["sizes_held"]; ok || served.readAt != 0 || len(served.tables) == 0 {
		t.Fatalf("after the start read, sizes_held's size served %v, %s %d, and %d table sizes; want none, none, and other tables present",
			ok, store.DBSizesReadAtMetric, served.readAt, len(served.tables))
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ACCESS EXCLUSIVE lock to be granted", granted); err != nil {
		t.Fatalf("lock sizes_held in access exclusive mode: %v", err)
	}
	if err := exclusive.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the same server's incomplete retry to serve sizes_held on /metrics", func() bool {
		served = scrapeSizes(t, ctx, process)
		_, ok := served.tables["sizes_held"]
		return ok && served.readAt > 0
	})
	requireServedSize(t, ctx, database, served, "sizes_held", `pg_total_relation_size('sizes_held')`)
}

func TestSizeReadsRetryIncompleteAfterAMinuteAndCompleteAfterADay(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	execSQL(t, ctx, database, `create table sizes_held (id bigint primary key)`)
	reader := lockHolder(t, ctx, database)
	if _, err := reader.Exec(ctx, `lock table sizes_held in access share mode`); err != nil {
		t.Fatal(err)
	}
	exclusive := lockHolder(t, ctx, database)
	granted := askForAccessExclusive(ctx, exclusive, "sizes_held")
	testwait.Eventually(t, "the ACCESS EXCLUSIVE asked for on sizes_held to wait", func() bool {
		var waiting int
		err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where relation = 'sizes_held'::regclass and mode = 'AccessExclusiveLock' and not granted`).Scan(&waiting)
		if err != nil {
			t.Fatalf("read the ACCESS EXCLUSIVE lock queue: %v", err)
		}
		return waiting > 0
	})
	fake := clocktest.New(time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC))
	start := fake.Now()
	registry := metrics.New()
	sizes := store.NewDBSizes(database.Pool, registry, store.DBSizeInterval)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		sizes.RunOn(ctx, fake, time.Minute)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the size reader to stop", stopped)
	}()
	awaitSizeReadTimer(t, fake, start.Add(time.Minute))
	served := parseSizes(t, registry.Text(store.DBTableBytesMetric, store.DBIndexBytesMetric, store.DBSizesReadAtMetric))
	if _, ok := served.tables["sizes_held"]; ok || served.readAt != 0 || len(served.tables) == 0 {
		t.Errorf("after the start read, sizes_held's size served %v, %s %d, and %d table sizes; want none, none, and every other table's",
			ok, store.DBSizesReadAtMetric, served.readAt, len(served.tables))
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the ACCESS EXCLUSIVE lock to be granted", granted); err != nil {
		t.Fatalf("lock sizes_held in access exclusive mode: %v", err)
	}
	if err := exclusive.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Advance(time.Minute)
	awaitSizeReadTimer(t, fake, start.Add(time.Minute+24*time.Hour))
	served = parseSizes(t, registry.Text(store.DBTableBytesMetric, store.DBIndexBytesMetric, store.DBSizesReadAtMetric))
	if _, ok := served.tables["sizes_held"]; !ok || served.readAt == 0 {
		t.Fatalf("after the incomplete retry, sizes_held's size served %v and %s %d; want both present", ok, store.DBSizesReadAtMetric, served.readAt)
	}
	requireServedSize(t, ctx, database, served, "sizes_held", `pg_total_relation_size('sizes_held')`)
	execSQL(t, ctx, database, `create table sizes_after_complete (id bigint)`)
	fake.Advance(24*time.Hour - time.Nanosecond)
	beforeDay := parseSizes(t, registry.Text(store.DBTableBytesMetric, store.DBIndexBytesMetric, store.DBSizesReadAtMetric))
	if _, ok := beforeDay.tables["sizes_after_complete"]; ok {
		t.Fatal("the size reader sampled a new table before the daily interval ended")
	}
	fake.Advance(time.Nanosecond)
	awaitSizeReadTimer(t, fake, start.Add(time.Minute+48*time.Hour))
	served = parseSizes(t, registry.Text(store.DBTableBytesMetric, store.DBIndexBytesMetric, store.DBSizesReadAtMetric))
	requireServedSize(t, ctx, database, served, "sizes_after_complete", `pg_total_relation_size('sizes_after_complete')`)
}

func awaitSizeReadTimer(t *testing.T, fake *clocktest.Fake, want time.Time) {
	t.Helper()
	var armed []time.Time
	testwait.Eventually(t, "the size read to return and arm its next read", func() bool {
		armed = fake.Armed()
		return len(armed) > 0
	})
	if len(armed) != 1 || !armed[0].Equal(want) {
		t.Fatalf("the size reader armed %v, want its one next read at %s", armed, want.Format(time.RFC3339Nano))
	}
}

type servedSizes struct {
	tables, indexes map[string]int64
	readAt          int64
}

type relations struct {
	tables, indexes []string
}

func schemaRelations(t *testing.T, ctx context.Context, database *store.Store) (relations, int64) {
	t.Helper()
	var rels relations
	var at int64
	if err := database.Pool.QueryRow(ctx, `
		select
			array(select relname::text from pg_class
				where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p') and not relispartition
				order by 1),
			array(select i.relname::text from pg_index x
				join pg_class i on i.oid = x.indexrelid
				join pg_class c on c.oid = x.indrelid
				where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p')
					and not c.relispartition and not i.relispartition
				order by 1),
			floor(extract(epoch from clock_timestamp()))::bigint`).Scan(&rels.tables, &rels.indexes, &at); err != nil {
		t.Fatalf("read the schema's tables and indexes: %v", err)
	}
	return rels, at
}

func awaitSchemaSizes(t *testing.T, ctx context.Context, process *dispatchProcess, database *store.Store, extraIndexes ...string) servedSizes {
	t.Helper()
	var served servedSizes
	want, since := schemaRelations(t, context.WithoutCancel(ctx), database)
	wantIndexes := append(slices.Clone(want.indexes), extraIndexes...)
	var difference string
	testwait.Until(t, "a complete size read, begun after the test read pg_class, that serves each table and index of the schema", func() (string, bool) {
		scrapeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		served = scrapeSizes(t, scrapeCtx, process)
		if served.readAt <= since {
			if difference != "" {
				return fmt.Sprintf("no complete read begun after %d; the read before it: %s", since, difference), false
			}
			return fmt.Sprintf("no complete read begun after %d", since), false
		}
		var differences []string
		for _, series := range []struct {
			name   string
			served map[string]int64
			want   []string
		}{
			{store.DBTableBytesMetric, served.tables, want.tables},
			{store.DBIndexBytesMetric, served.indexes, wantIndexes},
		} {
			got := make([]string, 0, len(series.served))
			for name := range series.served {
				got = append(got, name)
			}
			if missing := without(series.want, got); len(missing) > 0 {
				differences = append(differences, fmt.Sprintf("%s serves no gauge of %d of the schema's %d: %v", series.name, len(missing), len(series.want), missing))
			}
			if extra := without(got, series.want); len(extra) > 0 {
				differences = append(differences, fmt.Sprintf("%s serves %d gauges that name none of the schema's: %v", series.name, len(extra), extra))
			}
		}
		difference = strings.Join(differences, "; ")
		if difference != "" {
			current, at := schemaRelations(t, context.WithoutCancel(ctx), database)
			if slices.Equal(want.tables, current.tables) && slices.Equal(want.indexes, current.indexes) {
				t.Fatalf("size read begun at %d differed from stable schema: %s", served.readAt, difference)
			}
			want, since = current, at
			wantIndexes = append(slices.Clone(want.indexes), extraIndexes...)
		}
		return difference, difference == ""
	})
	return served
}

func awaitReadAfter(t *testing.T, ctx context.Context, process *dispatchProcess, database *store.Store) servedSizes {
	t.Helper()
	_, since := schemaRelations(t, ctx, database)
	return testwait.Until(t, fmt.Sprintf("a complete size read begun after %d", since), func() (servedSizes, bool) {
		scrapeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		served := scrapeSizes(t, scrapeCtx, process)
		return served, served.readAt > since
	})
}

func requireServedSize(t *testing.T, ctx context.Context, database *store.Store, served servedSizes, table, size string) int64 {
	t.Helper()
	want := queryBytes(t, ctx, database, size)
	if got, ok := served.tables[table]; !ok || got != want {
		t.Errorf("%s{table=%q} = %d (served %v), want %s's %d", store.DBTableBytesMetric, table, got, ok, size, want)
	}
	return want
}

func queryBytes(t *testing.T, ctx context.Context, database *store.Store, expression string) int64 {
	t.Helper()
	var bytes int64
	if err := database.Pool.QueryRow(ctx, `select (`+expression+`)::bigint`).Scan(&bytes); err != nil {
		t.Fatalf("select %s: %v", expression, err)
	}
	return bytes
}

func scrapeSizes(t *testing.T, ctx context.Context, process *dispatchProcess) servedSizes {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, process.url("/metrics"), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics: status %d, error %v", response.StatusCode, err)
	}
	return parseSizes(t, body)
}

func parseSizes(t *testing.T, body []byte) servedSizes {
	t.Helper()
	sizes := servedSizes{tables: map[string]int64{}, indexes: map[string]int64{}}
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(line, store.DBSizesReadAtMetric+" "); ok {
			readAt, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			sizes.readAt = readAt
			continue
		}
		for _, series := range []struct {
			prefix string
			into   map[string]int64
		}{
			{store.DBTableBytesMetric + `{table="`, sizes.tables},
			{store.DBIndexBytesMetric + `{index="`, sizes.indexes},
		} {
			rest, ok := strings.CutPrefix(line, series.prefix)
			if !ok {
				continue
			}
			name, value, ok := strings.Cut(rest, `"} `)
			if !ok {
				t.Fatalf("a size sample with labels other than its name: %s", line)
			}
			bytes, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			series.into[name] = bytes
		}
	}
	return sizes
}

func sizeStatementsWaiting(ctx context.Context, database *store.Store) (int, error) {
	var waiting int
	err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+`
			and query like 'select pg_total_relation_size(%' and pid <> pg_backend_pid()`).Scan(&waiting)
	return waiting, err
}

func askForAccessExclusive(ctx context.Context, tx pgx.Tx, table string) <-chan error {
	granted := make(chan error, 1)
	go func() {
		_, err := tx.Exec(ctx, `lock table `+pgx.Identifier{table}.Sanitize()+` in access exclusive mode`)
		granted <- err
	}()
	return granted
}

func lockHolder(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a connection to hold a lock: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		t.Fatalf("let the lock's wait outlast the role's statement timeout: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds a lock: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func execSQL(t *testing.T, ctx context.Context, database *store.Store, sql string) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

func without(got, want []string) []string {
	var extra []string
	for _, member := range got {
		if !slices.Contains(want, member) {
			extra = append(extra, member)
		}
	}
	return extra
}
