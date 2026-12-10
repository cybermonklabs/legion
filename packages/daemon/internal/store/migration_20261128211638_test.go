package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The told migration adds the three told columns of step_starts at their defaults on every run it
// finds, 0, the empty string and null, so no publish is recorded and no notice has ended. Its way
// back, which an operator runs with every daemon of the database stopped before the release before
// starts, drops the three columns and deletes the migration's own version row, so the store reports
// that release's version again and the next Migrate adds the columns once more at their defaults.
//
// The control: a way back without its delete of the version row leaves the version recorded, so the
// roll forward's Migrate never adds the columns again.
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
	// The run's issue, whose own architect the step runs migration (20261207052831) names on a run of
	// the owner's acceptance that the release before started with no agent.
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
