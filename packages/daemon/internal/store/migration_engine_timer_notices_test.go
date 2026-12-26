package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestMigrationDropsTheEngineTimersNoticesTheLookBoundsAndTheTicksLists(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, unownedReleaseRemovedVersion)
	indexPredicate := func() string {
		t.Helper()
		var predicate string
		err := store.Pool().QueryRow(ctx, `select pg_get_expr(indpred, indrelid) from pg_index
			where indexrelid = 'outbox_project_kind_due'::regclass`).Scan(&predicate)
		if err != nil {
			t.Fatalf("read outbox_project_kind_due: %v", err)
		}
		return predicate
	}
	before := indexPredicate()
	for _, kind := range []string{"'check_look'", "'retro_bound'", "'check_bound'"} {
		if !strings.Contains(before, kind) {
			t.Fatalf("outbox_project_kind_due before migration: %s, want %s", before, kind)
		}
	}
	if _, err := store.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 1, 'todo', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ kind, payload string }{
		{"notice", `{"kind":"design-gate-overdue","role":"architect","treeGeneration":1,"reason":"overdue"}`},
		{"controller_notice", `{"kind":"tree-stalled","reason":"LEGION-208 has stopped"}`},
		{"retro_bound", `{"issue":"LEGION-208","generation":1}`},
		{"controller_notice", `{"kind":"tick","silent":[{"issue":"LEGION-208","role":"implementer","lastStep":"2026-12-24T00:00:00Z","silent":"30m0s"}],"stalledMerges":[{"issue":"LEGION-208","task":"default","repo":"acme/widgets","number":7}]}`},
		{"controller_notice", `{"kind":"tick","held":[]}`},
		{"notice", `{"kind":"worker-died","role":"implementer"}`},
		{"dispatch_message", `{"kind":"tree-stalled","body":"unrelated row"}`},
		{"check_look", `{"look":2,"openedAt":"2026-12-24T00:00:00Z"}`},
		{"check_bound", `{"openedAt":"2026-12-24T00:00:00Z"}`},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', $2, 0, now(), '')`, row.kind, row.payload); err != nil {
			t.Fatalf("seed a %s row: %v", row.kind, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	after := indexPredicate()
	if strings.Contains(after, "'check_look'") || strings.Contains(after, "'retro_bound'") || !strings.Contains(after, "'check_bound'") {
		t.Fatalf("outbox_project_kind_due after migration: %s, want check_bound and neither retired timer kind", after)
	}
	rows, err := store.Pool().Query(ctx, `select kind || ':' || coalesce(payload->>'kind', '') || ':' || (payload ? 'silent')::text || ':' ||
		(payload ? 'stalledMerges')::text from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"controller_notice:tick:false:false",
		"controller_notice:tick:false:false",
		"notice:worker-died:false:false",
		"dispatch_message:tree-stalled:false:false",
		"check_bound::false:false",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("outbox after migration = %v, want %v", got, want)
	}
}
