package main

import (
	"debug/buildinfo"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZTheShippedServerEndsItsKeyFillAfterARestore(t *testing.T) {
	binary := cmdtest.Build(t, "envoy-dispatch")
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "-tags" {
			t.Fatalf("the server was built with the tags %q, so it is not the one that ships", setting.Value)
		}
	}
	const (
		marks = `select coalesce((select case when done_at is null then 'open' when started_at is null then 'half ended' else 'ended' end
			from key_fills where table_name = 'project_role_holder_marks'), 'no row')`
		left    = `select coalesce(string_agg(table_name, ' ' order by table_name), '') from key_fills where done_at is null`
		stopped = `select coalesce(stopped_because, '') from key_fill_control`
	)
	for _, c := range []struct{ name, statement, reopened string }{
		{"a restore opened every row again", `update key_fills set next_block = 0, stale = 0, done_at = null`, "open"},
		{"a restore opened every row as never begun", `update key_fills set next_block = 0, stale = 0, started_at = null, done_at = null`, "open"},
		{"every row is gone", `delete from key_fills`, "no row"},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := storetest.Open(t)
			fill := func(when string) {
				t.Helper()
				process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Binary: binary, ListedSettingsOnly: true})
				process.waitHealthy(t)
				migrateSQL(t, database, `update key_fill_control set paused = false, duty = 1, wal_bytes_per_second = $1`, int64(1)<<40)
				open, reason, began := "?", "", time.Now()
				for time.Since(began) < 90*time.Second {
					open, reason = migrateRead[string](t, database, left), migrateRead[string](t, database, stopped)
					if open == "" && migrateRead[int64](t, database, `select count(*) from key_fills`) > 100 || reason != "" {
						break
					}
					time.Sleep(100 * time.Millisecond)
				}
				t.Logf("ZZ %s, %s: after %s the open steps are %.200q, the stop is %q, the row of the marks: %s, rows: %d", c.name, when,
					time.Since(began).Round(time.Second), open, reason, migrateRead[string](t, database, marks), migrateRead[int64](t, database, `select count(*) from key_fills`))
				if open != "" || reason != "" {
					t.Fatalf("%s: the shipped server's key fill does not end", when)
				}
				stop(t, process)
			}
			fill("at first")
			migrateSQL(t, database, c.statement)
			if got := migrateRead[string](t, database, marks); got != c.reopened {
				t.Fatalf("after the restore the row of the marks is %q, want %q", got, c.reopened)
			}
			fill("after the restore")
		})
	}
}
