//go:build twobuild

package main

import (
	"fmt"
	"os"
	"slices"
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
		name, step  string
		restart     bool
		mustEnd     bool
		reset       bool
		fillRunning bool
	}
	for _, c := range []at{
		{name: "after its step", step: "ended", mustEnd: true},
		{name: "after its step, and the older server starts again", step: "ended", restart: true, mustEnd: true},
		{name: "in its step", step: "started", mustEnd: true},
		{name: "before its step", step: "waits", mustEnd: true},
		{name: "control, after its step, with the row opened again and the older server started again", step: "ended", reset: true, restart: true},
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
			stop(t, older)
			named, err := os.ReadFile(os.Getenv("ZZ_STEPS"))
			if err != nil {
				t.Fatal(err)
			}
			steps := strings.Fields(string(named))
			from := slices.Index(steps, "issue_role_holders")
			if from < 60 {
				t.Fatalf("the step is number %d of %d", from+1, len(steps))
			}
			duty := 0.3
			switch c.step {
			case "waits":
				from, duty = max(from-40, slices.Index(steps, "decision_keeps")+1), 0.005
			case "started":
				duty = 0.005
			}
			if err := pgx.BeginFunc(t.Context(), b.database.Pool, func(tx pgx.Tx) error {
				for _, statement := range []string{
					`set local session_replication_role = replica`,
					`insert into issue_role_holders (issue_key, role, session) select '` + issue + `', 'role-' || n, 'ses-' || n from generate_series(1, 60000) n`,
					`insert into issue_role_session_holders (issue_key, role, session) select '` + issue + `', 'role-' || n, 'ses-' || n from generate_series(1, 500) n`,
				} {
					if _, err := tx.Exec(t.Context(), statement); err != nil {
						return fmt.Errorf("%s: %w", statement, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			migrateSQL(t, b.database, `update key_fills set started_at = now() - interval '1 minute', done_at = now() where table_name = any($1)`, steps[:from])
			migrateSQL(t, b.database, `update key_fills set started_at = null, done_at = null, unsourced = null, next_block = 0, stale = 0, filled = 0 where table_name = any($1)`, steps[from:])
			migrateSQL(t, b.database, `update key_fill_control set duty = $1, wal_bytes_per_second = $2, paused = false, rest_until = null`, duty, int64(1)<<40)
			t.Logf("ZZ %s: %d steps, %d opened again from %s on, the step %s, %d rows without a key", c.name, len(steps), len(steps)-from, steps[from],
				migrateRead[string](t, b.database, zzStep), migrateRead[int64](t, b.database, `select count(*) from issue_role_holders where project_key is null`))

			older = b.startPrevious(t, quick)
			reached := zzUntil(t, b, "the step to be "+c.step, 4*time.Minute, func() bool {
				switch c.step {
				case "waits":
					return migrateRead[bool](t, b.database, `select exists (select from key_fills where done_at is not null and table_name = any($1))`, steps[from:])
				case "started":
					return migrateRead[bool](t, b.database, `select exists (select from key_fills where table_name = 'issue_role_holders' and filled > 0)`)
				}
				return migrateRead[string](t, b.database, zzStep) == c.step
			})
			zzPace(t, b, 0.005)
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
			for time.Since(ended) < 6*time.Minute {
				open, stopped = migrateRead[string](t, b.database, zzOpen), migrateRead[string](t, b.database, zzStop)
				if open == "" || stopped != "" {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			time.Sleep(5 * time.Second)
			var said []string
			for _, line := range strings.Split(older.Output.String()[mark:], "\n") {
				if strings.Contains(line, `"severity":"ERROR"`) && !strings.Contains(line, "ci_merged_head_runs") {
					said = append(said, line[:min(len(line), 500)])
				}
			}
			t.Logf("ZZ %s: after %s open %.300q, stopped %q, unsourced not counted: %s, %d errors: %s", c.name, time.Since(ended).Round(time.Second), open, stopped,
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

func TestZZTheCureOfAStoppedFill(t *testing.T) {
	b := unmigratedPair(t, openPreviousBuild(t))
	quick := map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
	older := b.startPrevious(t, quick)
	testwait.Eventually(t, "the older build to name its steps", func() bool {
		return migrateRead[bool](t, b.database, `select exists (select from key_fills where table_name = 'issue_role_holders')`)
	})
	stop(t, older)
	named, err := os.ReadFile(os.Getenv("ZZ_STEPS"))
	if err != nil {
		t.Fatal(err)
	}
	steps := strings.Fields(string(named))
	from := slices.Index(steps, "issue_role_holders")
	migrateSQL(t, b.database, `update key_fills set started_at = now() - interval '1 minute', done_at = now() where table_name = any($1)`, steps[:from])
	migrateSQL(t, b.database, `update key_fills set started_at = null, done_at = null, unsourced = null, next_block = 0, stale = 0, filled = 0 where table_name = any($1)`, steps[from:])
	b.migrateLane(t, b.executable)
	if hasTable(t, b.database, "issue_role_holders") {
		t.Fatal("the table still stands")
	}
	migrateSQL(t, b.database, `update key_fills set done_at = null where table_name = 'issue_role_holders'`)
	migrateSQL(t, b.database, `update key_fill_control set duty = 1, wal_bytes_per_second = $1, paused = false, rest_until = null`, int64(1)<<40)
	control := func() string {
		return migrateRead[string](t, b.database, `select 'paused ' || paused || ', stopped_because ' || coalesce(stopped_because, 'nothing') || ', open steps ' || (select count(*) from key_fills where done_at is null) from key_fill_control`)
	}
	until := func(what, sql string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Minute); !migrateRead[bool](t, b.database, sql); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no end of the wait for %s: %s: %s", what, control(), migrateRead[string](t, b.database, `select coalesce(string_agg(table_name, ', ' order by table_name), 'none') from key_fills where done_at is null`))
			}
		}
		t.Logf("ZZ %s: %s", what, control())
	}

	older = b.startPrevious(t, quick)
	until("the older build's fill stops at the table that is gone", `select stopped_because is not null from key_fill_control`)
	stopped := migrateRead[string](t, b.database, zzStop)
	if !strings.Contains(stopped, "42P01") {
		t.Fatalf("the fill stopped for another reason: %s", stopped)
	}
	migrateSQL(t, b.database, `update key_fills set done_at = now() where table_name = 'issue_role_holders'`)
	open := migrateRead[int64](t, b.database, `select count(*) from key_fills where done_at is null`)
	if open == 0 {
		t.Fatal("no step is left that could show whether the fill goes on")
	}

	var said, refused strings.Builder
	if code := keyFill(t.Context(), []string{"clear-stop", "--stop", stopped, "--repair", "the step of the dropped table has ended"}, b.databaseURL(t), &said, &refused); code != 0 {
		t.Fatalf("clear-stop ends with %d: %s", code, refused.String())
	}
	t.Logf("ZZ clear-stop says %q", said.String())
	time.Sleep(10 * time.Second)
	t.Logf("ZZ ten seconds after clear-stop alone: %s", control())
	if still := migrateRead[int64](t, b.database, `select count(*) from key_fills where done_at is null`); still != open || !migrateRead[bool](t, b.database, `select paused and stopped_because is null from key_fill_control`) {
		t.Errorf("after clear-stop alone %d steps are open, want %d and a pause", still, open)
	}
	migrateSQL(t, b.database, `update key_fill_control set paused = false`)
	until("after both steps the older build's fill reaches its end", `select not exists (select from key_fills where done_at is null)`)
	if migrateRead[string](t, b.database, zzStop) != "" {
		t.Errorf("the fill stands again: %s", control())
	}
	stop(t, older)

	migrateSQL(t, b.database, `update key_fills set next_block = 0, stale = 0, done_at = null`)
	t.Logf("ZZ after a restore's statement: %s", control())
	b.startCurrent(t, quick)
	until("this build's fill reaches its end after a restore", `select not exists (select from key_fills where done_at is null and table_name <> 'moved_post_writers') or (select paused from key_fill_control)`)
	left := migrateRead[string](t, b.database, `select coalesce(string_agg(table_name, ', ' order by table_name), 'none') from key_fills where done_at is null`)
	t.Logf("ZZ the rows that stay open after a restore: %s", left)
	if left != "moved_post_writers" {
		t.Errorf("after a restore these rows stay open: %s, want moved_post_writers alone, which a release pass ends", left)
	}
	if migrateRead[string](t, b.database, zzStop) != "" {
		t.Errorf("this build's fill stands: %s", control())
	}
}
