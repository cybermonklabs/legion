package store

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const outboxAwaitsPodVersion = 20261201160224

// The pod wait migration adds outbox.awaits_pod_since, null on every row it finds, since no release
// before it records a start's wait for its pod. Its way back, which an operator runs with every
// daemon of the database stopped before the release before starts, drops the column and deletes
// the migration's own version row, and deletes no outbox row: the store stands as it stood before
// the migration, every row it held still queued, and the next Migrate adds the column again, null
// on every row.
//
// The control: a way back without its delete of the version row leaves the version recorded, so the
// roll forward's Migrate never adds the column again.
func TestTheOutboxAwaitsPodMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = outboxAwaitsPodVersion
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
	column := `select exists (select 1 from information_schema.columns where table_name = 'outbox' and column_name = 'awaits_pod_since')`
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', 'LEGION-208', '{"op": "start", "tree": "LEGION-208", "role": "checker", "generation": 1}', 1, now(),
			'the start waits for its issue''s pod: checker of LEGION-208, in the pod pod-1')`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(`select count(*) = 1 and bool_and(awaits_pod_since is null) from outbox`) {
		t.Fatal("the migration gave the row it found a wait for its pod, want the column null on every row")
	}

	wayBack, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	exec(`update outbox set awaits_pod_since = now()`)
	exec(wayBack)
	if read(column) {
		t.Fatal("the way back left outbox.awaits_pod_since")
	}
	if !read(`select count(*) = 1 from outbox where issue = 'LEGION-208' and attempts = 1`) {
		t.Fatal("the way back took the queued start, want every row still queued as it was")
	}
	if !read(`select not exists (select 1 from schema_version where version = 20261201160224)`) {
		t.Fatal("the way back left the migration's version row, so the roll forward would not add the column again")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !read(column) || !read(`select bool_and(awaits_pod_since is null) from outbox`) {
		t.Fatal("the roll forward did not add outbox.awaits_pod_since again, null on every row")
	}
}
