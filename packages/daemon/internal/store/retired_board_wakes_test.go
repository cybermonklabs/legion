package store

import (
	"slices"
	"testing"
)

func TestBootRetiresOnlyItsProjectsQueuedBoardWakes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, 20261224053600)
	queue := func(kind, issue, payload, due string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3::jsonb, 0, $4::timestamptz, '')`, kind, issue, payload, due); err != nil {
			t.Fatalf("queue a %s row for %s: %v", kind, issue, err)
		}
	}
	const due, held = "2026-12-24T00:00:00Z", "2100-01-01T00:00:00Z"
	queueBoardWakes := func(project string) {
		t.Helper()
		queue("controller_notice", project, `{"kind":"tick"}`, due)
		queue("controller_notice", project+"-1", `{"kind":"triage"}`, due)
		queue("controller_notice", project+"-2", `{"kind":"todo"}`, held)
		queue("controller_notice", project+"-3", `{"kind":"slot-free"}`, due)
		queue("controller_notice", project, `{"kind":"project-paused"}`, due)
		queue("controller_notice", project, `{"kind":"project-resumed"}`, due)
		queue("controller_notice", project+"-5", `{"kind":"worker-died","role":"architect"}`, due)
	}
	queueBoardWakes("LEGION")
	queueBoardWakes("CIVIC")
	const byProject = `select to_jsonb(outbox)::text from outbox where project = $1 order by id`
	const beforeUpgrade = `select (to_jsonb(outbox) - 'write_mark')::text from outbox where project = $1 order by id`
	const queued = `select project || ' ' || kind || ' ' || (payload->>'kind') from outbox order by id`
	var ordinary []string
	for _, project := range []string{"LEGION", "CIVIC"} {
		queue("controller_notice", project+"-4", `{"kind":"session-store-fault","reason":"the store could not be read"}`, due)
		queue("notice", project+"-5", `{"kind":"worker-died","role":"implementer","reason":"the implementer died"}`, due)
		queue("notice", project+"-6", `{"kind":"child-closed","role":"architect"}`, due)
		ordinary = append(ordinary, project+" controller_notice session-store-fault", project+" notice worker-died", project+" notice child-closed")
		queue("controller_notice", project+"-4", `{"kind":"tree-stalled","reason":"the tree has not moved"}`, due)
		ordinary = append(ordinary, project+" controller_notice tree-stalled")
	}
	civic := rowsAsText(t, store, beforeUpgrade, "CIVIC")
	legion := rowsAsText(t, store, beforeUpgrade, "LEGION")
	if len(legion) != 11 || len(civic) != 11 {
		t.Fatalf("seeded rows: %d for LEGION, %d for CIVIC; want 11 for each", len(legion), len(civic))
	}
	if applied, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	} else if applied == 0 {
		t.Fatal("schema upgrade applied no migrations")
	}
	if got := rowsAsText(t, store, byProject, "CIVIC"); !slices.Equal(got, civic) {
		t.Fatalf("the shared schema migration changed CIVIC's rows before its daemon upgraded: got %d, want %d unchanged", len(got), len(civic))
	}
	if got := rowsAsText(t, store, byProject, "LEGION"); !slices.Equal(got, legion) {
		t.Fatalf("the shared schema migration changed LEGION's rows before its daemon booted: got %d, want %d unchanged", len(got), len(legion))
	}

	boot := func(project string) {
		t.Helper()
		if err := store.RetireObsoleteWorkAtBoot(ctx, project); err != nil {
			t.Fatalf("retire work at %s boot: %v", project, err)
		}
	}
	assertLegionBoot := func() {
		t.Helper()
		boot("LEGION")
		if got := rowsAsText(t, store, byProject, "CIVIC"); !slices.Equal(got, civic) {
			t.Fatalf("LEGION boot changed CIVIC's rows: got %d, want %d unchanged", len(got), len(civic))
		}
		if got := rowsAsText(t, store, `select project || ' ' || kind || ' ' || (payload->>'kind')
			from outbox where project = 'LEGION' order by id`); !slices.Equal(got, ordinary[:4]) {
			t.Fatalf("LEGION rows after boot = %q, want %q", got, ordinary[:4])
		}
	}
	assertLegionBoot()
	queueBoardWakes("LEGION")
	assertLegionBoot()
	boot("CIVIC")
	if got := rowsAsText(t, store, queued); !slices.Equal(got, ordinary) {
		t.Fatalf("rows after CIVIC's own boot = %q, want %q", got, ordinary)
	}
}
