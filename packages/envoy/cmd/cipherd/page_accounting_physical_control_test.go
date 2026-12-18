//go:build hotreadsprocess

package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pagePhysicalControlConn(t testing.TB, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal("connect physical control")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Error("close physical control")
		}
	})
	return conn
}

func TestPageAccountingPhysicalVacuumAttributionPostgres18(t *testing.T) {
	t.Parallel()
	// No process stack or populated measurement corpus is used by this control.
	dsn := storetest.URL(t)
	setup := pagePhysicalControlConn(t, dsn)
	if _, err := setup.Exec(t.Context(), `create table page_physical_control(id int,pad text,payload text) with(autovacuum_enabled=false,toast.autovacuum_enabled=false);
		alter table page_physical_control alter pad set storage plain;
		alter table page_physical_control alter payload set storage external;
		insert into page_physical_control select i,repeat('h',6000),repeat(md5(i::text),512)from generate_series(1,32)i`); err != nil {
		t.Fatal("populate physical control")
	}
	var heap, toast uint32
	if err := setup.QueryRow(t.Context(), `select oid,reltoastrelid from pg_class where oid='page_physical_control'::regclass`).Scan(&heap, &toast); err != nil || toast == 0 {
		t.Fatal("missing control heap/TOAST")
	}
	if err := setup.Close(t.Context()); err != nil {
		t.Fatal("close source before file-copy clone")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse owned control URL")
	}
	other := testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), config.Database, "page_physical_other", "search_path="+config.RuntimeParams["search_path"])
	for _, target := range []struct {
		name, dsn string
		own       bool
	}{{"own", dsn, true}, {"same_oid_other_database", other, false}} {
		for _, relation := range []struct {
			name, options string
			oid           uint32
		}{{"heap", "process_toast false", heap}, {"toast", "process_main false", toast}} {
			t.Run(target.name+"/"+relation.name, func(t *testing.T) {
				vacuum := pagePhysicalControlConn(t, target.dsn)
				monitor := pagePhysicalControlConn(t, dsn)
				if _, err := vacuum.Exec(t.Context(), `set vacuum_cost_delay='10ms';set vacuum_cost_limit=1`); err != nil {
					t.Fatal("configure controlled vacuum cost")
				}
				var datid, gotHeap, gotToast uint32
				if err := vacuum.QueryRow(t.Context(), `select d.oid,c.oid,c.reltoastrelid from pg_database d cross join pg_class c where d.datname=current_database()and c.oid='page_physical_control'::regclass`).Scan(&datid, &gotHeap, &gotToast); err != nil || gotHeap != heap || gotToast != toast {
					t.Fatal("clone does not share exact heap/TOAST OIDs")
				}
				pid := vacuum.PgConn().PID()
				ctx, cancel := context.WithCancel(testwait.Context(t))
				done := make(chan struct{})
				var vacuumErr error
				go func() {
					defer close(done)
					_, vacuumErr = vacuum.Exec(ctx, `vacuum(disable_page_skipping,index_cleanup off,`+relation.options+`)page_physical_control`)
				}()
				t.Cleanup(func() { cancel(); <-done })
				testwait.Until(t, "real vacuum progress in its own database", func() (bool, bool) {
					var seen bool
					if err := monitor.QueryRow(t.Context(), `select exists(select 1 from pg_stat_progress_vacuum where pid=$1 and datid=$2 and relid=$3)`, pid, datid, relation.oid).Scan(&seen); err != nil {
						t.Fatal("read actual vacuum progress")
					}
					if !seen {
						select {
						case <-done:
							t.Fatal("vacuum ended without a progress witness")
						default:
						}
					}
					return seen, seen
				})
				var raw []byte
				if err := monitor.QueryRow(t.Context(), pageAccountingPhysicalSQL, []string{"page_physical_control"}).Scan(&raw); err != nil {
					t.Fatal("read actual process physical-state SQL")
				}
				var rows []struct {
					Active bool   `json:"active_vacuum"`
					Toast  uint32 `json:"toast_oid"`
				}
				if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 || rows[0].Active != target.own || rows[0].Toast != toast {
					t.Fatalf("database/heap/TOAST attribution: %s", raw)
				}
				<-done
				if vacuumErr != nil {
					t.Fatal("real controlled vacuum did not complete")
				}
				t.Logf("real VACUUM completed pid=%d datid=%d heap=%d toast=%d observed_relid=%d own=%t physical=%s", pid, datid, heap, toast, relation.oid, target.own, raw)
			})
		}
	}
}
