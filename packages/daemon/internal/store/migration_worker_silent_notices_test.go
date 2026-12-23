package store

import (
	"context"
	"slices"
	"testing"
)

const obsoleteWorkerSilentNotice = "worker-silent"

// The upgrade drops the two obsolete notice kinds the silence sweep wrote, worker-silent and
// worker-background-stalled, from both outbox lanes, and leaves every other row: a notice of a kind
// still written, and a row of another outbox kind whose payload happens to carry the same kind.
func TestMigrationDropsTheSilenceSweepsNotices(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, 20261222161319)
	if _, err := store.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'todo', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ kind, payload string }{
		{"notice", `{"kind":"worker-silent","role":"implementer"}`},
		{"controller_notice", `{"kind":"worker-silent","role":"implementer"}`},
		{"notice", `{"kind":"worker-background-stalled","role":"implementer","reason":"adoption is held"}`},
		{"controller_notice", `{"kind":"worker-background-stalled","role":"implementer"}`},
		{"notice", `{"kind":"worker-stalled","role":"implementer","reason":"the turn ended"}`},
		{"dispatch_message", `{"kind":"worker-silent","body":"unrelated row"}`},
		{"dispatch_message", `{"kind":"worker-background-stalled","body":"unrelated row"}`},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("seed a %s row: %v", row.kind, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows, err := store.Pool().Query(ctx, `select kind || ':' || (payload->>'kind') from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		got = append(got, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"notice:worker-stalled", "dispatch_message:worker-silent", "dispatch_message:worker-background-stalled"}
	if !slices.Equal(got, want) {
		t.Fatalf("outbox after migration = %v, want %v", got, want)
	}
}
