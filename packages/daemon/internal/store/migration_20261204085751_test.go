package store

import (
	"slices"
	"strings"
	"testing"
)

// capPromptVersion is the version of the migration this file tests, which inserts the outbox kind
// cap_prompt into outbox_kinds.
const capPromptVersion = 20261204085751

// capPromptRelease names the release whose way back the migration's header carries, as a failure
// to read that block names it.
const capPromptRelease = "the release that keeps the cap's prompt for its agent"

// 20261204085751 inserts the outbox kind cap_prompt into outbox_kinds, so the outbox takes a row of
// it, which the foreign key refused before the migration (23503). Its way back, the migration's
// header's last paragraph as docs/rollbacks/20261204085751_cap_prompt.md carries it, run on a
// connection of its own over a store that holds a cap_prompt row and a hook_prompt row, deletes the
// cap_prompt row, keeps the hook_prompt row, deletes the kind's row of outbox_kinds and the
// migration's version row, so the outbox refuses a cap_prompt row again. The rollback file says
// each statement runs again with no error, so the block runs a second time and must leave the store
// as the first run left it. The roll forward applies the migration again, and the outbox takes the
// kind again.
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
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", capPromptRelease, block)
	}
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
