package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const agentMessageKindVersion = 20261203093000

const agentMessageKindRelease = "the release that adds the outbox kind agent_message"

func TestMigrationOutboxKindAgentMessage(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, agentMessageKindVersion-1)
	if err := queueRowOfKind(store, "agent_message"); !refusedForItsKind(err) {
		t.Fatalf("an agent_message row queued before the migration: %v; want outbox_kind_fkey to refuse it (23503)", err)
	}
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

func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const archived = "LEGION-9876"
	execAll(t, store,
		`insert into run_retros (issue, generation, tree, started_at)
		 values ('LEGION-9876', 7, 'LEGION-9876', '2026-12-01T09:00:00Z')`,
		`insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
		 values
		   ('LEGION-9876', 7, 'one', 'LEGION-9876', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z', '2026-12-02T10:00:00Z',
		    'legion-legion-legion-9876-implementer', 0, '2026-12-01T11:00:00Z', 'passed', 'report'),
		   ('LEGION-9876', 7, 'two', 'LEGION-9876', '2026-12-01T12:00:00Z', '2026-12-01T12:00:00Z', '2026-12-02T12:00:00Z',
		    'legion-legion-legion-9876-implementer-2', 0, '2026-12-02T12:00:00Z', 'stopped', 'agent_gone')`)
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
	if got := rowsAsText(t, store, `select coalesce(to_regclass('run_retros')::text, 'none')`); !slices.Equal(got, []string{"none"}) {
		t.Fatalf("run_retros after the deeper rollback = %v; want the old release's schema with no run summary table", got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the rollback: %v", err)
	}
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		retros, err := record.NewStore().RetrosOfRun(ctx, tx, archived, 7)
		if err != nil {
			return err
		}
		if len(retros) != 2 || retros[0].Task != "one" || retros[0].EndedBy != record.RetroEndReport ||
			retros[1].Task != "two" || retros[1].EndedBy != record.RetroEndAgentGone {
			t.Fatalf("archived retros after the roll-forward = %+v; want both tasks with their distinct outcomes", retros)
		}
		if !retros[0].StartedAt.IsZero() || !retros[1].StartedAt.IsZero() {
			t.Fatalf("archived retros after roll-forward claim a start of the missing issue run: %+v", retros)
		}
		return nil
	}); err != nil {
		t.Fatalf("read archived retro records after the roll-forward: %v", err)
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
