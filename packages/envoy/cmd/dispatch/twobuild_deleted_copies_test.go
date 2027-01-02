//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheOlderBuildServesWhereTheCopiesAreDeleted runs the migrations of the newer build under a server of the older one, whose
// key fill has the questions and the short answers still to do.
func TestTheOlderBuildServesWhereTheCopiesAreDeleted(t *testing.T) {
	t.Parallel()
	openReleaseBeforeBuild(t)
	s := oneSourceServersOf(t, newTwoBuildsOnThePreviousSchema(t))
	s.env["DISPATCH_TEST_LEASE_INTERVAL"] = "1s"
	migrateSQL(t, s.builds.database, `update key_fill_control set paused = true, duty = 1, wal_bytes_per_second = 1::bigint << 40`)
	s.startOlder(t)
	w := s.newWorld(t, s.older, "the copies that go")
	if err := w.ask(s.older, "quoting question", w.agent(), "issues/"+w.issue, map[string]any{"actor": w.session("asking")}); err != nil {
		t.Fatal(err)
	}
	write := func(when, role string) {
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
	}
	write("before the migrations", "before")

	if err := pgx.BeginFunc(s.ctx, s.builds.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`update asks set project_key = null`, `update going_requests set project_key = null`,
			`update key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('asks', 'going_requests')`,
		} {
			if _, err := tx.Exec(s.ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.builds.migrateLane(t, s.builds.executable)
	if left := queryRows(t, s.builds, "look for the tables that go", `select relname::text from pg_class where relname in ('ask_followers', 'going_events')`); len(left) != 0 {
		t.Fatalf("the migrations of the newer build left %q, so the older build still has what this test takes away", left)
	}
	write("after the migrations", "after")

	migrateSQL(t, s.builds.database, `update key_fill_control set paused = false`)
	testwait.Until(t, "the older build's key fill to end", func() ([]string, bool) {
		left := queryRows(t, s.builds, "read the steps that are left", `select table_name from key_fills where done_at is null
			union all select stopped_because from key_fill_control where stopped_because is not null`)
		done, err := s.builds.database.KeyFillsDone(s.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return left, done
	})
	if left := queryRows(t, s.builds, "read the rows without a key", `
		select 'question ' || id from asks where project_key is null union all select 'short answer ' || id from going_requests where project_key is null`); len(left) != 0 {
		t.Errorf("after the key fill %q have no key", left)
	}
	shown, err := w.question(s.older, w.ids["quoting question"])
	if err != nil {
		t.Fatal(err)
	}
	var sessions []string
	for _, follower := range shown.Followers {
		sessions = append(sessions, follower.SessionID)
	}
	for _, role := range []string{"before", "after"} {
		if !slices.Contains(sessions, w.session(role)["id"]) {
			t.Errorf("the older build shows the followers %q, which leave out the one %s the migrations", sessions, role)
		}
	}
}
