//go:build multiprocess

package main

import (
	"context"
	"fmt"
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

// These are A's migrations above the incorporated main db3dc1a4. Subsequent protocol/read-view
// requests add their own arm here, not a second fixture-only migration harness. Each arm removes
// its files to obtain the preceding schema and applies their original embedded text with the real
// runner while the legacy reader and writer remain open.
var graphMigrationArms = []struct {
	name  string
	files []string
}{
	{"protocol zero schema and arrivals", []string{"20261210183000_graph_transaction_protocol.up.sql", "20261210183001_graph_transaction_arrivals.up.sql"}},
}

func TestAddedMigrationsApplyBesideOpenGraphTransactions(t *testing.T) {
	// Not parallel: the 60-second outer bound stops a broken migration/probe, rather than
	// defining an expected lock duration, and the probe must be observed before it times out.
	for _, arm := range graphMigrationArms {
		t.Run(arm.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			db, err := store.Open(ctx, storetest.Empty(t))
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
					if strings.TrimSuffix(entry.Name(), ".up.sql") == strings.TrimSuffix(file, ".up.sql") || strings.TrimSuffix(entry.Name(), ".census.sql") == strings.TrimSuffix(file, ".up.sql") || strings.TrimSuffix(entry.Name(), ".down.sql") == strings.TrimSuffix(file, ".up.sql") {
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
			if err := db.MigrateSet(ctx, baseline); err != nil {
				t.Fatal(err)
			}
			connect := func() *pgx.Conn {
				t.Helper()
				conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close(context.Background()) })
				return conn
			}
			readerConn, writerConn, censusConn := connect(), connect(), connect()
			reader, err := readerConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Rollback(context.Background())
			if _, err := reader.Exec(ctx, `select 1 from graph_nodes limit 1; select 1 from graph_tuples limit 1`); err != nil {
				t.Fatal(err)
			}
			writer, err := writerConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			if _, err := writer.Exec(ctx, `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('person','migration-lock-probe','probe','value','legacy',now(),'{}',0)`); err != nil {
				t.Fatal(err)
			}
			before := graphLegacyCatalog(t, ctx, censusConn)
			migrations, err := pgmigrate.Load(full, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			report, err := pgmigrate.Census(ctx, censusConn, migrations, "schema_migrations", pgmigrate.CensusOptions{LongTransaction: time.Nanosecond})
			if err != nil {
				t.Fatal(err)
			}
			if report.Refused() {
				t.Fatalf("census refused A beside legacy transactions: %+v", report.Pending)
			}
			for _, entry := range report.Pending {
				t.Logf("census admitted %s: %+v", entry.Migration.Name, entry.Tables)
			}
			if err := db.Migrate(ctx); err != nil {
				t.Fatalf("real runner beside open legacy reader/writer: %v", err)
			}
			if after := graphLegacyCatalog(t, ctx, censusConn); !slices.Equal(before, after) {
				t.Fatalf("A changed a graph table's columns/indexes/constraints/triggers\nbefore=%v\nafter=%v", before, after)
			}
			for _, file := range arm.files {
				var recorded bool
				if err := censusConn.QueryRow(ctx, `select exists (select from schema_migrations where name=$1)`, file).Scan(&recorded); err != nil || !recorded {
					t.Fatalf("runner recorded %s=%v: %v", file, recorded, err)
				}
				t.Logf("runner applied %s while reader pid=%d and writer pid=%d remained in their transactions", file, readerConn.PgConn().PID(), writerConn.PgConn().PID())
			}
			// The same census must refuse the control by the held graph table's name. A tiny age
			// threshold gives the fresh test holders the same verdict as a long production holder.
			probe := pgmigrate.Migration{Version: 20261211193000, Name: "20261211193000_graph_lock_probe.up.sql", SQL: `alter table graph_tuples add column probe bigint`}
			control, err := pgmigrate.Census(ctx, censusConn, append(slices.Clone(migrations), probe), "schema_migrations", pgmigrate.CensusOptions{LongTransaction: time.Nanosecond})
			if err != nil {
				t.Fatal(err)
			}
			if !control.Refused() || !strings.Contains(fmt.Sprint(control.Pending), "graph_tuples") {
				t.Fatalf("census did not refuse graph_tuples probe: %+v", control.Pending)
			}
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
					err := censusConn.QueryRow(ctx, `select exists (select from pg_locks l where l.locktype='relation' and l.relation='graph_tuples'::regclass and l.mode='AccessExclusiveLock' and not l.granted and (pg_blocking_pids(l.pid) && $1::integer[]))`, []int32{int32(readerConn.PgConn().PID()), int32(writerConn.PgConn().PID())}).Scan(&waits)
					if err == nil && waits {
						observed = true
					}
				}
			}
		})
	}
}

// graphLegacyCatalog records the real graph table catalog on both sides of A, not SQL spelling.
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
