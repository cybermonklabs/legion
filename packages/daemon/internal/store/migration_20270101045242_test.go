package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestTheOutboxFirstReadingMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = 20270101045242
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
	column := `select exists (select 1 from information_schema.columns where table_name = 'outbox' and column_name = 'first_reading')`
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('dispatch_status', 'LEGION-208', '{"kind": "person-handover", "status": "todo", "observedStatus": "triage"}', 1, now(),
			'set Dispatch issue LEGION-208 to todo: the reply was lost')`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select count(*) = 1 and bool_and(first_reading is null) from outbox`) {
		t.Fatal("the migration gave the row it found a first reading, want the column null on every row")
	}

	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(`update outbox set first_reading = 2`)
	exec(wayBack)
	if read(column) {
		t.Fatal("the way back left outbox.first_reading")
	}
	if !read(`select count(*) = 1 from outbox where issue = 'LEGION-208' and attempts = 1`) {
		t.Fatal("the way back took the queued handover, want every row still queued as it was")
	}
	if !read(`select not exists (select 1 from schema_version where version = 20270101045242)`) {
		t.Fatal("the way back left the migration's version row, so the roll forward would not add the column again")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(column) || !read(`select bool_and(first_reading is null) from outbox`) {
		t.Fatal("the roll forward did not add outbox.first_reading again, null on every row")
	}
}
