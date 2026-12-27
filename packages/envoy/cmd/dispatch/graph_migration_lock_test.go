//go:build multiprocess

package main

import (
	"context"
	"errors"
	"os"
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

var graphMigrationArms = []struct {
	name      string
	files     []string
	following string
}{
	{"protocol zero schema and arrivals", []string{"20261224201607_graph_transaction_protocol.up.sql", "20261224201635_graph_transaction_arrivals.up.sql"}, "99990101000000_graph_lock_following.up.sql"},
}

func graphMigrationPartition(t *testing.T, source []pgmigrate.Migration, files []string) (base, added fstest.MapFS) {
	t.Helper()
	base = fstest.MapFS{}
	added = fstest.MapFS{}
	for _, migration := range source {
		// Main can acquire higher versions while the graph migrations are under review.
		set := base
		if slices.Contains(files, migration.Name) {
			set = added
		}
		set["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
	}
	for _, file := range files {
		if added["migrations/"+file] == nil {
			t.Fatalf("required added migration %s is absent", file)
		}
	}
	return base, added
}

func requireGraphMigrationBase(t *testing.T, ctx context.Context, db *store.Store, embedded []pgmigrate.Migration, additions []string) {
	t.Helper()
	var versions []int64
	if err := db.Pool.QueryRow(ctx, `select array_agg(version order by version) from schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if len(versions) == 0 {
		t.Fatal("the migration runner recorded no base versions")
	}
	for _, migration := range embedded {
		_, recorded := slices.BinarySearch(versions, int64(migration.Version))
		if recorded == slices.Contains(additions, migration.Name) {
			t.Errorf("before the lock probe, recorded %s=%t, want %t", migration.Name, recorded, !recorded)
		}
	}
	if len(versions)+len(additions) != len(embedded) || t.Failed() {
		t.Fatalf("the runner recorded %d base versions before %d additions, want all %d embedded versions", len(versions), len(additions), len(embedded))
	}
	t.Logf("before the lock probe, the runner recorded %d base versions: %v", len(versions), versions)
}

//nolint:paralleltest // The observer must see the ALTER probe waiting on graph_tuples before the probe returns under its 15-second deadline.
func TestAddedMigrationsApplyBesideOpenGraphTransactions(t *testing.T) {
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
			if arm.following != "" {
				text, err := os.ReadFile("testdata/" + arm.following)
				if err != nil {
					t.Fatal(err)
				}
				following = fstest.MapFS{"migrations/" + arm.following: &fstest.MapFile{Data: text}}
			}
			baseline, added := graphMigrationPartition(t, embedded, arm.files)
			if err := db.MigrateSet(setup, baseline); err != nil {
				t.Fatalf("apply incorporated base before %s: %v", arm.name, err)
			}
			requireGraphMigrationBase(t, setup, db, embedded, arm.files)
			if following != nil {
				err := db.MigrateSet(setup, following)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "42883" || !strings.Contains(pgErr.Message, "graph_tx_open(") {
					t.Fatalf("following protocol caller before %s: %v; want undefined graph_tx_open", arm.name, err)
				}
				t.Logf("negative control: %s before %s: %v", arm.following, arm.name, pgErr)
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
				t.Logf("control: %s after %s committed one probe tuple", arm.following, arm.name)
			}
			probe := pgmigrate.Migration{Version: 20261217193000, Name: "20261217193000_graph_lock_probe.up.sql", SQL: `alter table graph_tuples add column probe bigint`}
			probeSet := fstest.MapFS{"migrations/" + probe.Name: &fstest.MapFile{Data: []byte(probe.SQL)}}
			probeCtx, cancelProbe := context.WithTimeout(ctx, 15*time.Second)
			defer cancelProbe()
			done := make(chan error, 1)
			go func() { done <- db.MigrateSet(probeCtx, probeSet) }()
			observed := false
			ticks := time.NewTicker(10 * time.Millisecond)
			defer ticks.Stop()
			for {
				select {
				case err := <-done:
					if err == nil || !observed {
						t.Fatalf("probe result=%v observed-ungranted=%v; want an observed blocked ALTER and failure", err, observed)
					}
					t.Logf("negative control: ungranted graph_tuples lock observed, runner refused: %v", err)
					return
				case <-ctx.Done():
					t.Fatalf("blocked ALTER did not return before the 60-second run bound: %v", ctx.Err())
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
