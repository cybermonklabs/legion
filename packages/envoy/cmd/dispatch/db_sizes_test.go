package main

import (
	"cmp"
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
)

// TestTheServerServesTheSizeOfEachTableAndIndex starts a server on a migrated database and reads
// its size series: one gauge for each table and each index of the schema, by its name, read at the
// start and again at each interval, partitions under their partitioned table, a request answered
// while a read waits on a lock, and a table an ACCESS EXCLUSIVE lock holds skipped with no wait,
// its last size still served.
func TestTheServerServesTheSizeOfEachTableAndIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	_, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, Env: map[string]string{"DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"},
	})
	process.waitHealthy(t)

	awaitSchemaSizes(t, ctx, process, database, "")

	execSQL(t, ctx, database, `create table sizes_probe (id bigint primary key)`)
	served := awaitSchemaSizes(t, ctx, process, database, "sizes_probe")
	var tableBytes, indexBytes int64
	if err := database.Pool.QueryRow(ctx, `select pg_total_relation_size('sizes_probe'), pg_relation_size('sizes_probe_pkey')`).Scan(&tableBytes, &indexBytes); err != nil {
		t.Fatal(err)
	}
	if got := served.tables["sizes_probe"]; got != tableBytes {
		t.Errorf("%s{table=\"sizes_probe\"} = %d, want pg_total_relation_size's %d", store.DBTableBytesMetric, got, tableBytes)
	}
	if got := served.indexes["sizes_probe_pkey"]; got != indexBytes {
		t.Errorf("%s{index=\"sizes_probe_pkey\"} = %d, want pg_relation_size's %d", store.DBIndexBytesMetric, got, indexBytes)
	}

	// A partitioned table with two partitions, an index on the partitioned table that each
	// partition's own index is attached to, and an index of each partition attached to none, named
	// after its partition as each project's _hnsw graph is.
	execSQL(t, ctx, database, `
		create table sizes_parts (k text, id bigint) partition by list (k);
		create table sizes_parts_a partition of sizes_parts for values in ('a');
		create table sizes_parts_b partition of sizes_parts for values in ('b');
		create index sizes_parts_id on sizes_parts (id);
		create index sizes_parts_a_extra on sizes_parts_a (k);
		create index sizes_parts_b_extra on sizes_parts_b (k);
		insert into sizes_parts select 'a', n from generate_series(1, 500) n;
		insert into sizes_parts select 'b', n from generate_series(1, 300) n`)
	served = awaitSchemaSizes(t, ctx, process, database, "sizes_parts", "sizes_parts_extra")
	var partsBytes, partsIDBytes, partsExtraBytes int64
	if err := database.Pool.QueryRow(ctx, `
		select (select sum(pg_total_relation_size(relid))::bigint from pg_partition_tree('sizes_parts')),
		       (select sum(pg_relation_size(relid))::bigint from pg_partition_tree('sizes_parts_id')),
		       pg_relation_size('sizes_parts_a_extra') + pg_relation_size('sizes_parts_b_extra')`).Scan(&partsBytes, &partsIDBytes, &partsExtraBytes); err != nil {
		t.Fatal(err)
	}
	for _, size := range []struct {
		series, label string
		got, want     int64
	}{
		{store.DBTableBytesMetric, "table=\"sizes_parts\"", served.tables["sizes_parts"], partsBytes},
		{store.DBIndexBytesMetric, "index=\"sizes_parts_id\"", served.indexes["sizes_parts_id"], partsIDBytes},
		{store.DBIndexBytesMetric, "index=\"sizes_parts_extra\"", served.indexes["sizes_parts_extra"], partsExtraBytes},
	} {
		if size.got != size.want || size.want == 0 {
			t.Errorf("%s{%s} = %d, want the sum over the partitions, %d", size.series, size.label, size.got, size.want)
		}
	}

	// A read's ACCESS SHARE on sizes_probe queues behind an ACCESS EXCLUSIVE asked for and not yet
	// granted, which waits behind a reader's ACCESS SHARE: the read skips only a lock granted, so
	// it waits, until its lock timeout. A request answered while a read still waits did not wait
	// for it. The two holders are connections of their own, so the test's reads keep its pool.
	reader := lockHolder(t, ctx, database)
	if _, err := reader.Exec(ctx, `lock table sizes_probe in access share mode`); err != nil {
		t.Fatal(err)
	}
	exclusive := lockHolder(t, ctx, database)
	granted := make(chan error, 1)
	go func() {
		_, err := exclusive.Exec(ctx, `lock table sizes_probe in access exclusive mode`)
		granted <- err
	}()
	testwait.Until(t, "a size read waiting on the lock asked for on sizes_probe", func() (string, bool) {
		waiting, err := sizeReadsWaiting(ctx, database)
		return fmt.Sprintf("%d size reads waiting on a lock (%v)", waiting, err), err == nil && waiting > 0
	})
	process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if waiting, err := sizeReadsWaiting(ctx, database); err != nil || waiting == 0 {
		t.Errorf("after the request answered, %d size reads waited on the lock (%v): the request was not answered while a read was held", waiting, err)
	}

	// With the ACCESS EXCLUSIVE granted, each read skips sizes_probe, waits for no lock, says so,
	// and still serves the size its last read served.
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-granted; err != nil {
		t.Fatalf("lock sizes_probe in access exclusive mode: %v", err)
	}
	const skippedLine = "dispatch: the size read skipped what an ACCESS EXCLUSIVE lock held"
	skips := len(process.logLines(skippedLine))
	testwait.Until(t, "two size reads that skip sizes_probe", func() (int, bool) {
		lines := process.logLines(skippedLine)
		return len(lines), len(lines) >= skips+2 && strings.Contains(lines[len(lines)-1], "table sizes_probe")
	})
	if waiting, err := sizeReadsWaiting(ctx, database); err != nil || waiting > 0 {
		t.Errorf("with the ACCESS EXCLUSIVE lock granted, %d size reads wait on a lock (%v), want none", waiting, err)
	}
	if got := scrapeSizes(t, process).tables["sizes_probe"]; got != tableBytes {
		t.Errorf("with sizes_probe skipped, %s{table=\"sizes_probe\"} = %d, want its last read's %d", store.DBTableBytesMetric, got, tableBytes)
	}
	if err := exclusive.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// servedSizes is one scrape of the size series: bytes by table and by index.
type servedSizes struct {
	tables, indexes map[string]int64
}

// relations is the tables and indexes the size series should serve, by name.
type relations struct {
	tables, indexes []string
}

// schemaRelations reads from pg_class the tables of the schema that are no partition, and the
// indexes that are no partition of a partitioned index, of those tables.
func schemaRelations(t *testing.T, ctx context.Context, database *store.Store) relations {
	t.Helper()
	var rels relations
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
				order by 1)`).Scan(&rels.tables, &rels.indexes); err != nil {
		t.Fatalf("read the schema's tables and indexes: %v", err)
	}
	return rels
}

// awaitSchemaSizes waits until a scrape serves a gauge of table, of any table where it is "", and
// one gauge for each table and index of schemaRelations and of extraIndexes and no other, and
// answers that scrape. It waits rather than compares one scrape, since a relation the server makes
// in the background, a search index at its start, can come between a read and the test's read of
// pg_class.
func awaitSchemaSizes(t *testing.T, ctx context.Context, process *dispatchProcess, database *store.Store, table string, extraIndexes ...string) servedSizes {
	t.Helper()
	var served servedSizes
	testwait.Until(t, "a size read that serves "+cmp.Or(table, "a table")+" and each table and index of the schema", func() (string, bool) {
		served = scrapeSizes(t, process)
		if _, ok := served.tables[table]; len(served.tables) == 0 || table != "" && !ok {
			return "no read that serves " + cmp.Or(table, "a table"), false
		}
		// Not ctx itself: Until asks once more at the moment testwait.Context's bound ends, and the
		// difference that last ask reads is its failure, which names a relation with no gauge.
		want := schemaRelations(t, context.WithoutCancel(ctx), database)
		want.indexes = append(want.indexes, extraIndexes...)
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
		return strings.Join(differences, "; "), len(differences) == 0
	})
	return served
}

// scrapeSizes reads the two size series from process's /metrics.
func scrapeSizes(t *testing.T, process *dispatchProcess) servedSizes {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/metrics", "", nil)
	if answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %s", answer)
	}
	sizes := servedSizes{tables: map[string]int64{}, indexes: map[string]int64{}}
	for line := range strings.Lines(string(answer.body)) {
		for _, series := range []struct {
			prefix string
			into   map[string]int64
		}{
			{store.DBTableBytesMetric + `{table="`, sizes.tables},
			{store.DBIndexBytesMetric + `{index="`, sizes.indexes},
		} {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), series.prefix)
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

// sizeReadsWaiting counts the size reads that wait on a lock in the test's database, by the
// opening of their statement: pg_stat_activity keeps only its first track_activity_query_size
// bytes (1,024 by default), which end before the size functions.
func sizeReadsWaiting(ctx context.Context, database *store.Store) (int, error) {
	var waiting int
	err := database.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock'
			and ltrim(regexp_replace(query, '\s+', ' ', 'g')) like 'with locked as ( select relation from pg_locks %'
			and pid <> pg_backend_pid()`).Scan(&waiting)
	return waiting, err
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
