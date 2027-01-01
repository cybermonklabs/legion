package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestTheOwnerToldMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261128211638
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
	columns := `select (select count(*) from information_schema.columns where table_name = 'step_starts'
		and column_name in ('owner_told_launch', 'owner_told_session', 'owner_notice_ended_at'))`
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'accepting', 'accepting', 1, 'in_progress', 'A', 1)`)
	exec(`insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
		values ('LEGION-208', 'default', 'step', 5, 1, '', 'open', now(), '{}')`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select owner_told_launch = 0 and owner_told_session = '' and owner_notice_ended_at is null from step_starts`) {
		t.Fatal("the migration gave the run it found a told mark or an end of its notice, want the defaults")
	}

	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	restorePositionalStorage(t, st)
	exec(wayBack)
	if !read(columns + ` = 0`) {
		t.Fatal("the way back left a told column of step_starts")
	}
	if !read(`select not exists (select 1 from schema_version where version = 20261128211638)`) {
		t.Fatal("the way back left the migration's version row, so the roll forward would not add the columns again")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(columns+` = 3`) || !read(`select owner_told_launch = 0 and owner_told_session = '' and owner_notice_ended_at is null from step_starts`) {
		t.Fatal("the roll forward did not add the three told columns again at their defaults")
	}
}
