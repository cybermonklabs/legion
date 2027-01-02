//go:build twobuild

package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	zzStep = `select coalesce((select case when done_at is not null then 'ended' when started_at is not null then 'started' else 'waits' end from key_fills where table_name = 'issue_role_holders'), 'no row')`
	zzOpen = `select coalesce(string_agg(table_name, ', ' order by table_name), '') from key_fills where done_at is null`
	zzStop = `select coalesce(stopped_because, case when paused then 'paused without a reason' else '' end) from key_fill_control`
)

func zzPace(t *testing.T, b *twoBuilds, duty float64) {
	t.Helper()
	migrateSQL(t, b.database, `update key_fill_control set duty = $1, wal_bytes_per_second = $2 where not paused or stopped_because is null`, duty, int64(1)<<40)
}

func zzUntil(t *testing.T, b *twoBuilds, what string, within time.Duration, seen func() bool) bool {
	t.Helper()
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if seen() {
			return true
		}
		if stop := migrateRead[string](t, b.database, zzStop); stop != "" {
			t.Logf("ZZ the fill stands while the test waits for %s: %s", what, stop)
			return false
		}
	}
	return false
}

func TestZZDropBesideARunningFill(t *testing.T) {
	type at struct {
		name, step              string
		restart, mustEnd, reset bool
	}
	for _, c := range []at{
		{name: "after its step", step: "ended", mustEnd: true},
		{name: "after its step, and the older server starts again", step: "ended", restart: true, mustEnd: true},
		{name: "in its step", step: "started", mustEnd: true},
		{name: "before its step", step: "waits", mustEnd: true},
		{name: "control, after its step, with the row opened again", step: "ended", reset: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := unmigratedPair(t, openPreviousBuild(t))
			quick := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
			older := b.startPrevious(t, quick)
			older.createProject(t, "ZZA", "A project")
			issue := createLegionIssue(t, older, "ZZA", "An issue with holders")
			testwait.Eventually(t, "the older build to name its steps", func() bool {
				return migrateRead[bool](t, b.database, `select exists (select from key_fills where table_name = 'issue_role_holders')`)
			})
			if err := pgx.BeginFunc(t.Context(), b.database.Pool, func(tx pgx.Tx) error {
				for _, statement := range []string{
					`set local session_replication_role = replica`,
					`insert into issue_role_holders (issue_key, role, session) select '` + issue + `', 'role-' || n, 'ses-' || n from generate_series(1, 4000) n`,
					`insert into issue_role_session_holders (issue_key, role, session) select '` + issue + `', 'role-' || n, 'ses-' || n from generate_series(1, 500) n`,
					`update issues set project_key = null`,
				} {
					if _, err := tx.Exec(t.Context(), statement); err != nil {
						return fmt.Errorf("%s: %w", statement, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			t.Logf("ZZ %s: %d steps, the step %s", c.name, migrateRead[int64](t, b.database, `select count(*) from key_fills`), migrateRead[string](t, b.database, zzStep))

			migrateSQL(t, b.database, `update key_fill_control set duty = 0.3, wal_bytes_per_second = $1, paused = false`, int64(1)<<40)
			reached := zzUntil(t, b, "the step to be "+c.step, 4*time.Minute, func() bool {
				if c.step == "waits" {
					return migrateRead[bool](t, b.database, `select exists (select from key_fills where done_at is not null)`)
				}
				return migrateRead[string](t, b.database, zzStep) == c.step
			})
			if c.step == "waits" {
				zzPace(t, b, 0.02)
			} else {
				zzPace(t, b, 0.001)
			}
			state := func() string {
				return migrateRead[string](t, b.database, `select 'the step ' || (`+zzStep+`) || ' (next_block ' || coalesce((select next_block::text from key_fills where table_name = 'issue_role_holders'), '-') || ', filled ' || coalesce((select filled::text from key_fills where table_name = 'issue_role_holders'), '-') || '), ' ||
					(select count(*) from key_fills where done_at is not null) || ' ended, ' || (select count(*) from key_fills where done_at is null) || ' open, issues ' || coalesce((select case when done_at is not null then 'ended' when started_at is not null then 'started' else 'waits' end from key_fills where table_name = 'issues'), 'no row')`)
			}
			if !reached || migrateRead[string](t, b.database, zzStep) != c.step {
				t.Fatalf("the fill is not where the case needs it: %s, stopped %q", state(), migrateRead[string](t, b.database, zzStop))
			}
			t.Logf("ZZ %s: before the migration %s", c.name, state())
			mark := len(older.Output.String())
			began := migrateRead[time.Time](t, b.database, `select clock_timestamp()`)
			b.migrateLane(t, b.executable)
			if hasTable(t, b.database, "issue_role_holders") {
				t.Fatal("the table still stands")
			}
			t.Logf("ZZ %s: after the migration %s; the step ended while it ran: %t", c.name, state(), migrateRead[bool](t, b.database, `select exists (select from key_fills where table_name = 'issue_role_holders' and done_at > $1)`, began))
			if c.reset {
				migrateSQL(t, b.database, `update key_fills set done_at = null where table_name = 'issue_role_holders'`)
			}
			if c.restart {
				stop(t, older)
				older, mark = b.startPrevious(t, quick), 0
			}
			zzPace(t, b, 1)
			ended := time.Now()
			open, stopped := "?", ""
			for time.Since(ended) < 4*time.Minute {
				open, stopped = migrateRead[string](t, b.database, zzOpen), migrateRead[string](t, b.database, zzStop)
				if open == "" || stopped != "" {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			time.Sleep(5 * time.Second)
			var said []string
			for _, line := range strings.Split(older.Output.String()[mark:], "\n") {
				for _, word := range []string{"42P01", "issue_role_holders", "does not exist", "the key fill failed", "the key fill goes on without", "level=ERROR", " ERROR "} {
					if strings.Contains(line, word) {
						said = append(said, line[:min(len(line), 500)])
						break
					}
				}
			}
			t.Logf("ZZ %s: after %s open %.300q, stopped %q, unsourced not counted: %s, %d lines: %s", c.name, time.Since(ended).Round(time.Second), open, stopped,
				migrateRead[string](t, b.database, `select coalesce(string_agg(table_name, ', ' order by table_name), 'none') from key_fills where unsourced is null`), len(said), strings.Join(said[:min(6, len(said))], " || "))
			if out := os.Getenv("ZZ_OUT"); out != "" {
				name := strings.NewReplacer(" ", "_", ",", "").Replace(c.name)
				if err := os.WriteFile(out+"/"+name+".log", []byte(older.Output.String()), 0o600); err != nil {
					t.Error(err)
				}
			}
			if c.mustEnd && (open != "" || stopped != "" || len(said) != 0) {
				t.Errorf("the older release's fill does not reach its end cleanly")
			}
			if c.reset && stopped == "" {
				t.Errorf("the control sees no stop")
			}
		})
	}
}
