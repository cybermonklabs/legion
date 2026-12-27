package store

import (
	"slices"
	"testing"
)

const capPromptVersion = 20261204085751

const capPromptRelease = "the release that keeps the cap's prompt for its agent"

func TestTheCapPromptMigrationAddsItsKindAndItsWayBackTakesItOut(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, capPromptVersion-1)
	if err := queueRowOfKind(store, "cap_prompt"); !refusedForItsKind(err) {
		t.Fatalf("queueing a cap_prompt row before the migration = %v, want the foreign key to refuse it (23503)", err)
	}
	migrateThrough(t, store, capPromptVersion)
	for _, kind := range []string{"cap_prompt", "hook_prompt"} {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Fatalf("queue a %s row after the migration: %v", kind, err)
		}
	}

	block := wayBackOf(t, capPromptVersion, capPromptRelease)
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got, want := rowsAsText(t, store, `select kind from outbox order by id`), []string{"hook_prompt"}; !slices.Equal(got, want) {
			t.Fatalf("the outbox after run %d of the way back = %q, want %q: the cap_prompt row goes, and every other row stays", run, got, want)
		}
		if got := rowsAsText(t, store, `select kind from outbox_kinds where kind = 'cap_prompt'`); len(got) != 0 {
			t.Fatalf("outbox_kinds after run %d of the way back holds %q, want no cap_prompt", run, got)
		}
		if got := rowsAsText(t, store, `select version::text from schema_version where version = $1`, capPromptVersion); len(got) != 0 {
			t.Fatalf("schema_version after run %d of the way back holds %q, want no row of %d", run, got, capPromptVersion)
		}
		if err := queueRowOfKind(store, "cap_prompt"); !refusedForItsKind(err) {
			t.Fatalf("queueing a cap_prompt row after run %d of the way back = %v, want the foreign key to refuse it (23503)", run, err)
		}
	}

	migrateThrough(t, store, capPromptVersion)
	if err := queueRowOfKind(store, "cap_prompt"); err != nil {
		t.Fatalf("queue a cap_prompt row after the roll forward: %v", err)
	}
}
