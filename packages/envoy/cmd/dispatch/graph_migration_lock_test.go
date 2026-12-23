//go:build multiprocess

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Each arm names the migrations one change adds. A later migration that must apply beside open
// graph transactions adds its own arm here, not a second migration harness. Setup uses only
// versions before the first file in the arm. The real runner applies only the arm's embedded
// files while the legacy reader and writer remain open.
var graphMigrationArms = []struct {
	name      string
	files     []string
	following *pgmigrate.Migration
}{
	{"protocol zero schema and arrivals", []string{"20261223031940_graph_transaction_protocol.up.sql", "20261223032022_graph_transaction_arrivals.up.sql"}, &followingGraphMigration},
}

const followingGraphMigrationFile = "99990101000000_graph_lock_following.up.sql"

// This is a real graph writer, not just a higher version in the source list: its first protocol
// call must fail before the arm, and its tuple must commit when the same file runs after the arm.
var followingGraphMigration = pgmigrate.Migration{
	Version: 99990101000000,
	Name:    followingGraphMigrationFile,
	SQL: `select set_config('dispatch.migration_file', '` + followingGraphMigrationFile + `', true);
select graph_tx_open('{"kind":"migration","service":"migration:` + followingGraphMigrationFile + `"}'::jsonb,
	'{}'::text[], '{}'::text[], '{person}'::text[], '{migration-lock-following}'::text[]);
select graph_tx_append_tuples('{person}'::text[], '{migration-lock-following}'::text[],
	'{probe}'::text[], '{value}'::text[], '{following}'::text[], '{true}'::boolean[]);
select graph_tx_seal();
set constraints graph_transactions_close immediate;`,
}

func graphMigrationPartition(t *testing.T, source []pgmigrate.Migration, files []string) (prefix, added fstest.MapFS) {
	t.Helper()
	added = fstest.MapFS{}
	first := 0
	for _, migration := range source {
		if !slices.Contains(files, migration.Name) {
			continue
		}
		if first == 0 || migration.Version < first {
			first = migration.Version
		}
		added["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
	}
	for _, file := range files {
		if added["migrations/"+file] == nil {
			t.Fatalf("required added migration %s is absent", file)
		}
	}
	prefix = fstest.MapFS{}
	for _, migration := range source {
		if migration.Version < first {
			prefix["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
		}
	}
	return prefix, added
}

func TestAddedMigrationsApplyBesideOpenGraphTransactions(t *testing.T) {
	// Not parallel: the 60-second bound stops a broken migration or probe, rather than defining
	// an expected lock duration, and the probe must be observed before it times out. It covers
	// only the remainder: opening the store, applying every earlier migration and setting up the
	// controls and open transactions take a bound of their own.
	for _, arm := range graphMigrationArms {
		t.Run(arm.name, func(t *testing.T) {
			setup, cancelSetup := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancelSetup()
			db, err := store.Open(setup, storetest.Empty(t))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Pool.Close()
			embedded, err := store.EmbeddedMigrations()
			if err != nil {
				t.Fatal(err)
			}
			var following fstest.MapFS
			if arm.following != nil {
				embedded = append(embedded, *arm.following)
				following = fstest.MapFS{"migrations/" + arm.following.Name: &fstest.MapFile{Data: []byte(arm.following.SQL)}}
			}
			baseline, added := graphMigrationPartition(t, embedded, arm.files)
			if err := db.MigrateSet(setup, baseline); err != nil {
				t.Fatalf("apply migration prefix before %s: %v", arm.name, err)
			}
			if following != nil {
				err := db.MigrateSet(setup, following)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "42883" || !strings.Contains(pgErr.Message, "graph_tx_open(") {
					t.Fatalf("following protocol caller before %s: %v; want undefined graph_tx_open", arm.name, err)
				}
				t.Logf("negative control: %s before %s: %v", arm.following.Name, arm.name, pgErr)
			}
			connect := func() *pgx.Conn {
				t.Helper()
				conn, err := pgx.ConnectConfig(setup, db.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close(context.Background()) })
				return conn
			}
			readerConn, writerConn, observerConn := connect(), connect(), connect()
			reader, err := readerConn.Begin(setup)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Rollback(context.Background()) }()
			if _, err := reader.Exec(setup, `select 1 from graph_nodes limit 1; select 1 from graph_tuples limit 1`); err != nil {
				t.Fatal(err)
			}
			writer, err := writerConn.Begin(setup)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			if _, err := writer.Exec(setup, `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','migration-lock-probe','probe','value','legacy',now(),'{}',0)`); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			before := graphLegacyCatalog(t, ctx, observerConn)
			if err := db.MigrateSet(ctx, added); err != nil {
				t.Fatalf("real runner beside open legacy reader/writer: %v", err)
			}
			if after := graphLegacyCatalog(t, ctx, observerConn); !slices.Equal(before, after) {
				t.Fatalf("%s changed a graph table's columns/indexes/constraints/triggers\nbefore=%v\nafter=%v", arm.name, before, after)
			}
			for _, file := range arm.files {
				var recorded bool
				if err := observerConn.QueryRow(ctx, `select exists (select from schema_migrations where name=$1)`, file).Scan(&recorded); err != nil || !recorded {
					t.Fatalf("runner recorded %s=%v: %v", file, recorded, err)
				}
				t.Logf("runner applied %s while reader pid=%d and writer pid=%d remained in their transactions", file, readerConn.PgConn().PID(), writerConn.PgConn().PID())
			}
			if following != nil {
				if err := db.MigrateSet(ctx, following); err != nil {
					t.Fatalf("following protocol caller after %s: %v", arm.name, err)
				}
				var tuples int
				if err := observerConn.QueryRow(ctx, `select count(*) from graph_tuples
					where from_kind = 'person' and from_id = 'migration-lock-following'
					  and kind = 'probe' and to_kind = 'value' and to_id = 'following' and asserted`).Scan(&tuples); err != nil || tuples != 1 {
					t.Fatalf("following protocol caller committed %d probe tuples: %v; want one", tuples, err)
				}
				t.Logf("control: %s after %s committed one probe tuple", arm.following.Name, arm.name)
			}
			// The real runner's ALTER control must queue for ACCESS EXCLUSIVE behind the open
			// graph transactions and fail within the bound.
			probe := pgmigrate.Migration{Version: 20261217193000, Name: "20261217193000_graph_lock_probe.up.sql", SQL: `alter table graph_tuples add column probe bigint`}
			probeSet := fstest.MapFS{"migrations/" + probe.Name: &fstest.MapFile{Data: []byte(probe.SQL)}}
			done := make(chan error, 1)
			go func() { done <- db.MigrateSet(ctx, probeSet) }()
			observed := false
			ticks := time.NewTicker(10 * time.Millisecond)
			defer ticks.Stop()
			for {
				select {
				case err := <-done:
					if err == nil || !observed {
						t.Fatalf("probe result=%v observed-ungranted=%v; want an observed blocked ALTER and failure", err, observed)
					}
					t.Logf("negative control: ungranted graph_tuples lock observed, runner refused within 60s: %v", err)
					return
				case <-ticks.C:
					var waits bool
					err := observerConn.QueryRow(ctx, `select exists (select from pg_locks l where l.locktype='relation' and l.relation='graph_tuples'::regclass and l.mode='AccessExclusiveLock' and not l.granted and pg_blocking_pids(l.pid) @> $1::integer[])`, []int32{int32(readerConn.PgConn().PID()), int32(writerConn.PgConn().PID())}).Scan(&waits)
					if err == nil && waits {
						observed = true
					}
				}
			}
		})
	}
}

// graphLegacyCatalog records the columns, indexes, constraints and triggers of graph_nodes and
// graph_tuples as the catalog holds them, not as SQL spells them.
func graphLegacyCatalog(t *testing.T, ctx context.Context, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(ctx, `select 'column:'||attrelid::regclass||':'||attname||':'||format_type(atttypid,atttypmod)||':'||attnotnull from pg_attribute where attrelid in ('graph_nodes'::regclass,'graph_tuples'::regclass) and attnum>0 and not attisdropped
	union all select 'index:'||indexrelid::regclass||':'||pg_get_indexdef(indexrelid) from pg_index where indrelid in ('graph_nodes'::regclass,'graph_tuples'::regclass)
	union all select 'constraint:'||conname||':'||pg_get_constraintdef(oid) from pg_constraint where conrelid in ('graph_nodes'::regclass,'graph_tuples'::regclass)
	union all select 'trigger:'||tgname||':'||pg_get_triggerdef(oid) from pg_trigger where tgrelid in ('graph_nodes'::regclass,'graph_tuples'::regclass) order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return result
}
