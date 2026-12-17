package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// claimMessageReportsVersion is the migration this file tests, which adds the claims columns the
// store's read and write of a claim name (claims.message_reports_at, claims.retired_at), so a test
// over an older schema applies it before either.
const claimMessageReportsVersion = 20261217013922

// The migration keeps no report time and no retirement for a claim it finds, so that claim takes
// a report of any time, as the release before took it. Its way back drops both columns and deletes
// the version row, so a roll forward adds them again, empty: no kept time a turn of the release
// before worked past marks the claim again, and no retirement older than one that release made
// refuses a report. A second run of the way back changes nothing.
func TestClaimMessageReportsUpgradeAndWayBack(t *testing.T) {
	t.Parallel()
	const version = claimMessageReportsVersion
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) bool {
		t.Helper()
		var got bool
		if err := st.Pool().QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1,
		'session', '/session.jsonl', 'idle', 0, 0, 0, 0)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select message_reports_at = '{}' and retired_at is null from claims`) {
		t.Fatal("the migration kept a report time or a retirement for a claim it found")
	}

	exec(`update claims set message_reports_at = array[now()], retired_at = now()`)
	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	for run := range 2 {
		if err := runWayBack(t, st, wayBack); err != nil {
			t.Fatalf("run %d of the way back: %v", run+1, err)
		}
		if read(`select exists (select 1 from information_schema.columns
				where table_name = 'claims' and column_name in ('message_reports_at', 'retired_at'))`) {
			t.Fatalf("run %d of the way back left a column of the migration", run+1)
		}
		if read(`select exists (select 1 from schema_version where version = 20261217013922)`) {
			t.Fatalf("run %d of the way back left the migration recorded", run+1)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select message_reports_at = '{}' and retired_at is null from claims`) {
		t.Fatal("the roll forward kept a report time or a retirement from before the way back")
	}
}
