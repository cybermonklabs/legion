package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// agentMessageKindVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const agentMessageKindVersion = 20261203093000

// agentMessageKindRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const agentMessageKindRelease = "the release that adds the outbox kind agent_message"

// 20261203093000 inserts agent_message into outbox_kinds, so the table admits every kind of the
// outbox lanes but those a later migration inserts (20261204085751's cap_prompt, and
// pullRequestsByRepositoryKinds, the two reads 20261204192929 inserts), and the foreign key
// outbox_kind_fkey holds outbox.kind to it.
// The negative controls are an agent_message row before the migration and a retired kind after it;
// the foreign key refuses both (SQLSTATE 23503).
func TestMigrationOutboxKindAgentMessage(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, agentMessageKindVersion-1)
	if err := queueRowOfKind(store, "agent_message"); !refusedForItsKind(err) {
		t.Fatalf("an agent_message row queued before the migration: %v; want outbox_kind_fkey to refuse it (23503)", err)
	}
	// The rows are read in byte order (collate "C"), the order slices.Sort gives, whatever the
	// server's collation.
	before := rowsAsText(t, store, `select kind from outbox_kinds order by kind collate "C"`)

	migrateThrough(t, store, agentMessageKindVersion)

	want := append(slices.Clone(before), "agent_message")
	slices.Sort(want)
	if got := rowsAsText(t, store, `select kind from outbox_kinds order by kind collate "C"`); !slices.Equal(got, want) {
		t.Errorf("outbox_kinds after the migration holds %v, want %v: the table before it with agent_message added", got, want)
	}
	if err := queueRowOfKind(store, "agent_message"); err != nil {
		t.Errorf("an agent_message row after the migration: %v; want it queued", err)
	}
	if err := queueRowOfKind(store, "merge_queue_publish"); !refusedForItsKind(err) {
		t.Errorf("a merge_queue_publish row after the migration: %v; want outbox_kind_fkey to refuse a kind no lane holds (23503)", err)
	}
}

// 20261203093000 applies whether or not outbox_kinds stands. On the first store the table stands,
// as on a store that applies the migrations in version order, and the migration inserts
// agent_message. On the second, outbox_kinds and outbox_kind_fkey were dropped first, as
// 20261207062440_drop_outbox_kinds drops them: Migrate applies every migration a store has not
// recorded, so such a store applies this one after the drop. The migration applies there with no
// error, records its version and changes no column or constraint, and the outbox queues an
// agent_message row, since no table holds outbox.kind any more.
func TestMigrationOutboxKindAgentMessageWithOrWithoutItsTable(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	index := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == agentMessageKindVersion })
	if index < 0 {
		t.Fatalf("no embedded migration has version %d", agentMessageKindVersion)
	}
	migration := all[index]
	// schema is every column and every constraint of the store's schema, which a migration that
	// changes nothing leaves as it found them.
	const schema = `select table_name || '.' || column_name from information_schema.columns where table_schema = current_schema()
		union all select conrelid::regclass::text || ' ' || conname from pg_constraint where connamespace = current_schema()::regnamespace
		order by 1`

	t.Run("the table stands", func(t *testing.T) {
		t.Parallel()
		store := emptyStore(t)
		migrateThrough(t, store, agentMessageKindVersion-1)
		if _, err := store.apply(t.Context(), migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		if got := rowsAsText(t, store, `select count(*)::text from outbox_kinds where kind = 'agent_message'`); !slices.Equal(got, []string{"1"}) {
			t.Errorf("agent_message rows of outbox_kinds after the migration: %v, want 1", got)
		}
	})

	t.Run("the table was dropped", func(t *testing.T) {
		t.Parallel()
		store := emptyStore(t)
		migrateThrough(t, store, agentMessageKindVersion-1)
		execAll(t, store, `alter table outbox drop constraint outbox_kind_fkey`, `drop table outbox_kinds`)
		before := rowsAsText(t, store, schema)
		if _, err := store.apply(t.Context(), migration); err != nil {
			t.Fatalf("apply %s over a store without outbox_kinds: %v; want its insert skipped", migration.Name, err)
		}
		if got := rowsAsText(t, store, schema); !slices.Equal(got, before) {
			t.Errorf("the columns and constraints after the migration differ from those before it:\nbefore %v\nafter  %v", before, got)
		}
		if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, agentMessageKindVersion); !slices.Equal(got, []string{"1"}) {
			t.Errorf("schema_version rows of %d after the migration: %v, want 1", agentMessageKindVersion, got)
		}
		if err := queueRowOfKind(store, "agent_message"); err != nil {
			t.Errorf("an agent_message row after the migration: %v; want it queued", err)
		}
	})
}

// The current store no longer holds outbox_kinds. A rollback first runs the newer migrations'
// ways back from their headers, which restore that table with agent_message still admitted.
// This migration's own way back removes its queued message and kind, keeps an ordinary notice,
// and can run twice. The remaining chain rolls back past run_retros without a copied inventory.
// A roll-forward restores the current schema, leaves the notice queued, and accepts agent_message.
func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	for _, kind := range []string{"agent_message", "notice"} {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Fatalf("queue %s before the rollback: %v", kind, err)
		}
	}
	conn := openWayBackConn(t, store)
	runTheWaysBack(t, conn, agentMessageKindVersion, 0, "LEGION")
	if got := rowsAsText(t, store, `select kind from outbox order by kind`); !slices.Equal(got, []string{"agent_message", "notice"}) {
		t.Fatalf("newer ways back left rows %v, want the message and the notice", got)
	}
	wayBack := wayBackOf(t, agentMessageKindVersion, agentMessageKindRelease)
	execAll(t, store, wayBack, wayBack)

	before := emptyStore(t)
	migrateThrough(t, before, agentMessageKindVersion-1)
	if got, want := rowsAsText(t, store, `select kind from outbox_kinds order by kind`), rowsAsText(t, before, `select kind from outbox_kinds order by kind`); !slices.Equal(got, want) {
		t.Fatalf("kinds after the agent-message way back = %v, want the previous migration's kinds %v", got, want)
	}
	if got := rowsAsText(t, store, `select kind from outbox order by kind`); !slices.Equal(got, []string{"notice"}) {
		t.Fatalf("rows after the agent-message way back = %v, want only the notice", got)
	}
	if err := queueRowOfKind(store, "agent_message"); !refusedForItsKind(err) {
		t.Fatalf("queue agent_message after its way back: %v; want outbox_kind_fkey to refuse it", err)
	}
	runTheWaysBack(t, conn, runRetrosVersion-1, agentMessageKindVersion-1, "LEGION")
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the rollback: %v", err)
	}
	if got := rowsAsText(t, store, `select kind from outbox order by kind`); !slices.Equal(got, []string{"notice"}) {
		t.Errorf("rows after the roll-forward = %v, want the notice kept and the old message gone", got)
	}
	if got := rowsAsText(t, store, `select coalesce(to_regclass('outbox_kinds')::text, 'none')`); !slices.Equal(got, []string{"none"}) {
		t.Errorf("outbox_kinds after the roll-forward = %v, want the current schema with no table", got)
	}
	if err := queueRowOfKind(store, "agent_message"); err != nil {
		t.Errorf("queue agent_message after the roll-forward: %v", err)
	}
}

// If the guarded insert arrived after the table drop, its way back runs before the drop's way
// back. Restoring the table must not put agent_message back after its migration was rolled back.
func TestTheAgentMessageWayBackBeforeTheKindTableIsRestored(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	if err := queueRowOfKind(store, "agent_message"); err != nil {
		t.Fatal(err)
	}
	execAll(t, store,
		wayBackOf(t, agentMessageKindVersion, agentMessageKindRelease),
		wayBackOf(t, dropOutboxKindsVersion, dropOutboxKindsRelease),
	)
	if err := queueRowOfKind(store, "agent_message"); !refusedForItsKind(err) {
		t.Fatalf("queue agent_message after both ways back: %v; want its rolled-back kind refused", err)
	}
	if _, err := store.Migrate(t.Context()); err != nil {
		t.Fatalf("roll forward after the late migration's rollback: %v", err)
	}
	if err := queueRowOfKind(store, "agent_message"); err != nil {
		t.Errorf("queue agent_message after the roll-forward: %v", err)
	}
}
