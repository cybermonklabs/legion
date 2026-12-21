//go:build multiprocess

package main

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Each arm names the migrations one change adds. A later migration that must apply beside open
// graph transactions adds its own arm here, not a second migration harness. An arm removes its
// files to obtain the preceding schema and applies their embedded text with the real runner
// while the legacy reader and writer remain open.
var graphMigrationArms = []struct {
	name  string
	files []string
}{
	{"protocol zero schema and arrivals", []string{"20261221013128_graph_transaction_protocol.up.sql", "20261221013129_graph_transaction_arrivals.up.sql"}},
}

func TestAddedMigrationsApplyBesideOpenGraphTransactions(t *testing.T) {
	// Not parallel: the 60-second bound stops a broken migration or probe, rather than defining
	// an expected lock duration, and the probe must be observed before it times out. It covers
	// only the added migrations and the probe: opening the store, applying every earlier migration
	// and opening the legacy reader and writer take a bound of their own, which a cold or loaded
	// runner can need far more of.
	for _, arm := range graphMigrationArms {
		t.Run(arm.name, func(t *testing.T) {
			setup, cancelSetup := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancelSetup()
			db, err := store.Open(setup, storetest.Empty(t))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Pool.Close()
			full := store.Migrations()
			baseline := fstest.MapFS{}
			entries, err := fs.ReadDir(full, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]bool{}
			for _, entry := range entries {
				skip := false
				for _, file := range arm.files {
					if entry.Name() == file {
						found[file] = true
					}
					if strings.TrimSuffix(entry.Name(), ".up.sql") == strings.TrimSuffix(file, ".up.sql") || strings.TrimSuffix(entry.Name(), ".down.sql") == strings.TrimSuffix(file, ".up.sql") {
						skip = true
					}
				}
				if skip {
					continue
				}
				text, err := fs.ReadFile(full, "migrations/"+entry.Name())
				if err != nil {
					t.Fatal(err)
				}
				baseline["migrations/"+entry.Name()] = &fstest.MapFile{Data: text}
			}
			for _, file := range arm.files {
				if !found[file] {
					t.Fatalf("required added migration %s is absent", file)
				}
			}
			if err := db.MigrateSet(setup, baseline); err != nil {
				t.Fatal(err)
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
			if err := db.Migrate(ctx); err != nil {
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
					err := observerConn.QueryRow(ctx, `select exists (select from pg_locks l where l.locktype='relation' and l.relation='graph_tuples'::regclass and l.mode='AccessExclusiveLock' and not l.granted and (pg_blocking_pids(l.pid) && $1::integer[]))`, []int32{int32(readerConn.PgConn().PID()), int32(writerConn.PgConn().PID())}).Scan(&waits)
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
