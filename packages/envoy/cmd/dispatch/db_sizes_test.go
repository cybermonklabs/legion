package main

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// skippedLine is the log line of a size read that could not size a name because a lock held it.
const skippedLine = "dispatch: the size read skipped what a lock held"

// TestTheServerServesTheSizeOfEachTableAndIndex starts a server on a migrated database, reading
// the sizes each second, and reads its size series: one gauge for each table and each index of the
// schema under its folded name, a new table's at the next read, a partitioned table's summed over
// its partitions, a request answered while a read waits on a lock, a read that sizes every other
// relation while one waits out its lock timeout, and a table an ACCESS EXCLUSIVE lock holds
// skipped with no wait. A relation a read skips keeps its last size.
func TestTheServerServesTheSizeOfEachTableAndIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	_, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, Env: map[string]string{"DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"},
	})
	process.waitHealthy(t)

	awaitSchemaSizes(t, ctx, process, database)

	execSQL(t, ctx, database, `create table sizes_probe (id bigint primary key); create table sizes_grow (id bigint)`)
	served := awaitSchemaSizes(t, ctx, process, database)
	probeBytes := requireServedSize(t, ctx, database, served, "sizes_probe", `pg_total_relation_size('sizes_probe')`)
	if got, want := served.indexes["sizes_probe_pkey"], queryBytes(t, ctx, database, `pg_relation_size('sizes_probe_pkey')`); got != want {
		t.Errorf("%s{index=\"sizes_probe_pkey\"} = %d, want pg_relation_size's %d", store.DBIndexBytesMetric, got, want)
	}

	// A partitioned table with two partitions, an index on the partitioned table that each
	// partition's own index is attached to, and an index of each partition attached to none, as
	// each project's _hnsw graph is, which count under sizes_parts_btree.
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

	// A read's ACCESS SHARE on sizes_probe queues behind an ACCESS EXCLUSIVE asked for and not yet
	// granted, which waits behind a reader's ACCESS SHARE: the read skips only a lock granted, so
	// sizes_probe's statement waits out its lock timeout. A request answered while it waits did not
	// wait for the read. The holders are connections of their own, so the test's reads keep its pool.
	reader := lockHolder(t, ctx, database)
	if _, err := reader.Exec(ctx, `lock table sizes_probe in access share mode`); err != nil {
		t.Fatal(err)
	}
	exclusive := lockHolder(t, ctx, database)
	granted := askForAccessExclusive(ctx, exclusive, "sizes_probe")
	testwait.Until(t, "a size statement waiting on the lock asked for on sizes_probe", func() (string, bool) {
		waiting, err := sizeStatementsWaiting(ctx, database)
		return fmt.Sprintf("%d size statements waiting on a lock (%v)", waiting, err), err == nil && waiting > 0
	})
	process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if waiting, err := sizeStatementsWaiting(ctx, database); err != nil || waiting == 0 {
		t.Errorf("after the request answered, %d size statements waited on the lock (%v): the request was not answered while a read was held", waiting, err)
	}
	// Each read now waits out sizes_probe's statement and sizes every other relation: sizes_grow
	// gets its new size, and sizes_probe keeps its last.
	execSQL(t, ctx, database, `insert into sizes_grow select n from generate_series(1, 500) n`)
	served = awaitReadAfter(t, ctx, process, database)
	requireServedSize(t, ctx, database, served, "sizes_grow", `pg_total_relation_size('sizes_grow')`)
	if got := served.tables["sizes_probe"]; got != probeBytes {
		t.Errorf("with sizes_probe's statement held, %s{table=\"sizes_probe\"} = %d, want its last read's %d", store.DBTableBytesMetric, got, probeBytes)
	}

	// With the ACCESS EXCLUSIVE granted, each read skips sizes_probe, waits for no lock, says so,
	// and still serves its last size.
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-granted; err != nil {
		t.Fatalf("lock sizes_probe in access exclusive mode: %v", err)
	}
	skips := len(process.logLines(skippedLine))
	testwait.Until(t, "two size reads that skip sizes_probe", func() (int, bool) {
		lines := process.logLines(skippedLine)
		return len(lines), len(lines) >= skips+2 && strings.Contains(lines[len(lines)-1], "table sizes_probe")
	})
	if waiting, err := sizeStatementsWaiting(ctx, database); err != nil || waiting > 0 {
		t.Errorf("with the ACCESS EXCLUSIVE lock granted, %d size statements wait on a lock (%v), want none", waiting, err)
	}
	if got := scrapeSizes(t, process).tables["sizes_probe"]; got != probeBytes {
		t.Errorf("with sizes_probe skipped, %s{table=\"sizes_probe\"} = %d, want its last read's %d", store.DBTableBytesMetric, got, probeBytes)
	}
	if err := exclusive.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestAStartSizeReadALockQueueHoldsIsReadAgain starts a server with no interval hook, so the size
// read's interval is a day, while an ACCESS EXCLUSIVE asked for on a table waits behind an ACCESS
// SHARE. The start read waits out that table's lock timeout and is incomplete: it serves every
// other relation, that table no size, and no complete-read time. Once the locks are gone, the read
// again after a failed or incomplete one sizes the table, with no restart and long before a day.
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
	testwait.Until(t, "the ACCESS EXCLUSIVE asked for on sizes_held to wait", func() (string, bool) {
		var waiting int
		err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where relation = 'sizes_held'::regclass and mode = 'AccessExclusiveLock' and not granted`).Scan(&waiting)
		return fmt.Sprintf("%d waiting (%v)", waiting, err), err == nil && waiting > 0
	})
	_, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL})
	process.waitHealthy(t)
	testwait.Until(t, "the start read to skip sizes_held", func() (int, bool) {
		lines := process.logLines(skippedLine, "table sizes_held")
		return len(lines), len(lines) > 0
	})
	served := scrapeSizes(t, process)
	if _, ok := served.tables["sizes_held"]; ok || served.readAt != 0 || len(served.tables) == 0 {
		t.Errorf("after the start read, sizes_held's size served %v, %s %d, and %d table sizes; want none, none, and every other table's",
			ok, store.DBSizesReadAtMetric, served.readAt, len(served.tables))
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-granted; err != nil {
		t.Fatalf("lock sizes_held in access exclusive mode: %v", err)
	}
	if err := exclusive.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	served = testwait.Until(t, "a complete size read once the locks are gone, with no restart", func() (servedSizes, bool) {
		served := scrapeSizes(t, process)
		_, ok := served.tables["sizes_held"]
		return served, ok && served.readAt > 0
	})
	requireServedSize(t, ctx, database, served, "sizes_held", `pg_total_relation_size('sizes_held')`)
}

// servedSizes is one scrape of the size series: bytes by table and by index, and the Unix time the
// last complete read began, 0 where none is served.
type servedSizes struct {
	tables, indexes map[string]int64
	readAt          int64
}

// relations is the tables and indexes the size series should serve, by name.
type relations struct {
	tables, indexes []string
}

// schemaRelations reads from pg_class the tables of the schema that are no partition, and the
// indexes that are no partition of a partitioned index, of those tables, with the database's clock
// at the read in whole seconds.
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

// awaitSchemaSizes waits for a scrape of a complete size read that began after the test read
// pg_class, and that serves one gauge for each table and index of schemaRelations and of
// extraIndexes and no other, and answers that scrape. Where a read serves another set, it reads
// pg_class again and waits for a read that began after that, since a relation the server makes in
// the background, a search index at its start, can come between the two.
func awaitSchemaSizes(t *testing.T, ctx context.Context, process *dispatchProcess, database *store.Store, extraIndexes ...string) servedSizes {
	t.Helper()
	var served servedSizes
	var want relations
	since := int64(-1)
	// difference is the last complete read's that served another set, which the failure names
	// though the wait gave up waiting for the read after it.
	var difference string
	testwait.Until(t, "a complete size read, begun after the test read pg_class, that serves each table and index of the schema", func() (string, bool) {
		if since < 0 {
			// Not ctx itself: Until asks once more at the moment testwait.Context's bound ends, and
			// the difference that last ask reads is its failure, which names a relation with no gauge.
			want, since = schemaRelations(t, context.WithoutCancel(ctx), database)
			want.indexes = append(want.indexes, extraIndexes...)
		}
		served = scrapeSizes(t, process)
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
			{store.DBIndexBytesMetric, served.indexes, want.indexes},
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
			since = -1
		}
		return difference, difference == ""
	})
	return served
}

// awaitReadAfter waits for a scrape of a complete size read that began after this call, on the
// database's clock, and answers it.
func awaitReadAfter(t *testing.T, ctx context.Context, process *dispatchProcess, database *store.Store) servedSizes {
	t.Helper()
	_, since := schemaRelations(t, ctx, database)
	return testwait.Until(t, fmt.Sprintf("a complete size read begun after %d", since), func() (servedSizes, bool) {
		served := scrapeSizes(t, process)
		return served, served.readAt > since
	})
}

// requireServedSize fails the test unless served serves table at the bytes of size, an expression
// the test's database answers now, and answers them.
func requireServedSize(t *testing.T, ctx context.Context, database *store.Store, served servedSizes, table, size string) int64 {
	t.Helper()
	want := queryBytes(t, ctx, database, size)
	if got, ok := served.tables[table]; !ok || got != want {
		t.Errorf("%s{table=%q} = %d (served %v), want %s's %d", store.DBTableBytesMetric, table, got, ok, size, want)
	}
	return want
}

// queryBytes is the bigint expression answers on the test's database.
func queryBytes(t *testing.T, ctx context.Context, database *store.Store, expression string) int64 {
	t.Helper()
	var bytes int64
	if err := database.Pool.QueryRow(ctx, `select (`+expression+`)::bigint`).Scan(&bytes); err != nil {
		t.Fatalf("select %s: %v", expression, err)
	}
	return bytes
}

// scrapeSizes reads the size series from process's /metrics.
func scrapeSizes(t *testing.T, process *dispatchProcess) servedSizes {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/metrics", "", nil)
	if answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %s", answer)
	}
	sizes := servedSizes{tables: map[string]int64{}, indexes: map[string]int64{}}
	for line := range strings.Lines(string(answer.body)) {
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

// sizeStatementsWaiting counts the size read's table statements that wait on a lock in the test's
// database.
func sizeStatementsWaiting(ctx context.Context, database *store.Store) (int, error) {
	var waiting int
	err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+`
			and query like 'select pg_total_relation_size(%' and pid <> pg_backend_pid()`).Scan(&waiting)
	return waiting, err
}

// askForAccessExclusive asks for ACCESS EXCLUSIVE on table in tx, on a goroutine of its own, and
// answers the channel that takes the ask's error once it is granted or fails.
func askForAccessExclusive(ctx context.Context, tx pgx.Tx, table string) <-chan error {
	granted := make(chan error, 1)
	go func() {
		_, err := tx.Exec(ctx, `lock table `+pgx.Identifier{table}.Sanitize()+` in access exclusive mode`)
		granted <- err
	}()
	return granted
}

// lockHolder opens a transaction on a connection of its own to database, outside its pool, for
// a lock held across a stage; the test's end rolls it back and closes the connection.
func lockHolder(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a connection to hold a lock: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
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
