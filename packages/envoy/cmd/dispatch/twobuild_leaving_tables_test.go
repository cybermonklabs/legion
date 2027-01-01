//go:build twobuild

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheOlderBuildServesWhereTwoTablesLeftTheKeyFill takes the newer build away again and runs its migration's down file,
// as a return to the older build does.
func TestTheOlderBuildServesWhereTwoTablesLeftTheKeyFill(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	s.env["DISPATCH_TEST_LEASE_INTERVAL"] = "1s"
	migrateSQL(t, s.builds.database, `update key_fill_control set paused = true, duty = 1, wal_bytes_per_second = 1::bigint << 40`)
	s.startOlder(t)
	steps := testwait.Until(t, "the older build to name the steps of its key fill", func() ([]string, bool) {
		named := queryRows(t, s.builds, "read the steps of the key fill", `select table_name from key_fills where done_at is null`)
		return named, len(named) > 0
	})
	s.startNewer(t)
	w := s.newWorld(t, s.older, "two tables that left the key fill")
	if err := w.ask(s.older, "quoting question", w.agent(), "issues/"+w.issue, map[string]any{"actor": w.session("asking")}); err != nil {
		t.Fatal(err)
	}

	const keys = `select distinct 'follower ' || coalesce(project_key, 'none') from ask_followers where session_id = $1
		union all select distinct 'short answer ' || coalesce(project_key, 'none') from going_events where request_id = $2::text::uuid order by 1`
	write := func(when, role string) (session, request string) {
		t.Helper()
		if err := w.followAs(s.older, http.MethodPut, "quoting question", role); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		answer, err := w.startShortAnswer(s.older, when)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		answer.release()
		if _, err := w.endOf(answer); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		session, request = w.session(role)["id"], answer.id
		if held, want := queryRows(t, s.builds, "read the keys of what the older build wrote", keys, session, request), []string{"follower " + w.project, "short answer " + w.project}; !slices.Equal(held, want) {
			t.Errorf("%s the older build's rows hold the keys %q, want %q", when, held, want)
		}
		return session, request
	}
	session, request := write("while both builds run", "beside")
	s.stopNewer(t)
	write("after the newer build is gone", "after")

	if err := pgx.BeginFunc(s.ctx, s.builds.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`update asks set project_key = null`, `update ask_followers set project_key = null`, `update going_events set project_key = null`,
		} {
			if _, err := tx.Exec(s.ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fill := func(when string) {
		t.Helper()
		migrateSQL(t, s.builds.database, `update key_fill_control set paused = false`)
		testwait.Until(t, when+": the older build's key fill to end", func() ([]string, bool) {
			left := queryRows(t, s.builds, "read the steps that are left", `select table_name from key_fills where done_at is null and table_name = any($1)
				union all select stopped_because from key_fill_control where stopped_because is not null`, append(steps, "ask_followers", "going_events"))
			return left, len(left) == 0
		})
		migrateSQL(t, s.builds.database, `update key_fill_control set paused = true`)
	}
	const whole = `select xmin::text || to_jsonb(t)::text from ask_followers t union all select xmin::text || to_jsonb(t)::text from going_events t order by 1`
	before := queryRows(t, s.builds, "read the rows before the key fill", whole)
	fill("after the newer build is gone")
	if after := queryRows(t, s.builds, "read the rows after the key fill", whole); !slices.Equal(after, before) {
		t.Errorf("the older build's key fill left the rows\n%q\nwant them as before\n%q", after, before)
	}
	if left := queryRows(t, s.builds, "read the questions without a key", `select id::text from asks where project_key is null`); len(left) != 0 {
		t.Errorf("control: after the key fill the questions %q have no key", left)
	}

	down, err := os.ReadFile(filepath.Join(storeMigrationsDir, "migrations", "20270101150500_key_fill_leaves_followers_and_frames.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(s.ctx, s.builds.database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(s.ctx, string(down))
		return err
	}); err != nil {
		t.Fatalf("run the down file: %v", err)
	}
	if open, want := queryRows(t, s.builds, "read the open steps", `select table_name from key_fills where done_at is null and table_name in ('ask_followers', 'going_events') order by 1`), []string{"ask_followers", "going_events"}; !slices.Equal(open, want) {
		t.Errorf("after the down file the steps %q are open, want %q", open, want)
	}
	fill("after the down file")
	if held, want := queryRows(t, s.builds, "read the keys after the down file", keys, session, request), []string{"follower " + w.project, "short answer " + w.project}; !slices.Equal(held, want) {
		t.Errorf("after the down file and the key fill the rows hold the keys %q, want %q", held, want)
	}
}
