package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The first publish migration adds outbox.first_publish, null on every row it finds, since no
// release before it keeps a row's first publish. Its way back, which an operator runs with every
// daemon of the database stopped before the release before starts, drops the column and deletes
// the migration's own version row, and deletes no outbox row: the store stands as it stood before
// the migration, every row it held still queued, and the next Migrate adds the column again, null
// on every row.
func TestTheOutboxFirstPublishMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261222013901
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
	column := `select exists (select 1 from information_schema.columns where table_name = 'outbox' and column_name = 'first_publish')`
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('role_message', 'LEGION-208', '{"role": "legion-legion-legion-208-implementer", "body": "CI settled at head"}', 1, now(),
			'publish the message: listener returned 503 Service Unavailable')`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select count(*) = 1 and bool_and(first_publish is null) from outbox`) {
		t.Fatal("the migration gave the row it found a first publish, want the column null on every row")
	}

	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(`update outbox set first_publish = '{"message": "CI settled at head", "payload": "\"CI settled at head\"", "dedupe_key": "legion-outbox:1"}'`)
	exec(wayBack)
	if read(column) {
		t.Fatal("the way back left outbox.first_publish")
	}
	if !read(`select count(*) = 1 from outbox where issue = 'LEGION-208' and attempts = 1`) {
		t.Fatal("the way back took the queued message, want every row still queued as it was")
	}
	if !read(`select not exists (select 1 from schema_version where version = 20261222013901)`) {
		t.Fatal("the way back left the migration's version row, so the roll forward would not add the column again")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(column) || !read(`select bool_and(first_publish is null) from outbox`) {
		t.Fatal("the roll forward did not add outbox.first_publish again, null on every row")
	}
}
