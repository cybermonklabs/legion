package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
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
	// The lanes' kinds through outbox_kinds (laneKindsThroughOutboxKinds) and agent_message: a kind
	// a migration above this one inserts (20261204085751's cap_prompt, and 20261204192929's
	// pullRequestsByRepositoryKinds) is not in the table yet.
	lanes := []string{string(record.OutboxKindAgentMessage)}
	for _, kind := range laneKindsThroughOutboxKinds() {
		if !slices.Contains(pullRequestsByRepositoryKinds, kind) {
			lanes = append(lanes, string(kind))
		}
	}
	if got, wantLanes := rowsAsText(t, store, `select kind from outbox_kinds order by kind collate "C"`), slices.Compact(slices.Sorted(slices.Values(lanes))); !slices.Equal(got, wantLanes) {
		t.Errorf("outbox_kinds after the migration holds %v, want the lane and close-wait kinds, %v", got, wantLanes)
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

// A rollback past 20261126164240_run_retros starts with the ways back of
// 20261206031656_next_change_follows_repo and 20261204192929_pull_requests_by_repository_and_number,
// newest first, the second of which removes the queued rows of its two kinds, deletes them from
// outbox_kinds and keys pull_requests by the issue and the branch again. The cap prompt's way back
// runs next, which removes queued cap_prompt rows and deletes cap_prompt from outbox_kinds, as a
// rollback undoes the newest migration first, then the agent-message way back, which removes queued
// agent_message rows and deletes agent_message from outbox_kinds, before the outbox kinds' way back
// puts back outbox_kind_check from the remaining rows. The merged-into-issue-base, branch
// refusals, pull-requests-by-task, task copies, merged-new-work and done-by-checks ways back run
// next, then the controller publication cleanup removes the queued publication, its partial unique
// index and its version row. The merge-holds and run-retros ways back can then restore their older
// checks.
//
// Roll-forward runs every rolled-back migration again. outbox_kinds holds every seeded kind and
// still refuses merge_holds_changed. Only the rows removed by the rollback are gone.
func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seeded := rowsAsText(t, store, `select kind from outbox_kinds order by kind`)
	for _, kind := range []string{"agent_message", "cap_prompt", "pull_request_link_read", "pull_request_branch_read", "task_branch", "retro_bound", "project_controller_publish", "close_read", "close_wait_publish", "merge_read"} {
		if !slices.Contains(seeded, kind) {
			t.Fatalf("outbox_kinds holds %v, want %s among them", seeded, kind)
		}
	}
	for _, kind := range seeded {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Fatalf("queue the %s row outbox_kinds admits: %v", kind, err)
		}
	}

	exec := func(block string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("%s: %v", block, err)
		}
	}
	exec(wayBackOf(t, nextChangeFollowsRepoVersion, nextChangeFollowsRepoRelease))
	exec(wayBackOf(t, pullRequestsByRepositoryVersion, pullRequestsByRepositoryRelease))
	exec(wayBackOf(t, capPromptVersion, capPromptRelease))
	wayBack := wayBackOf(t, agentMessageKindVersion, agentMessageKindRelease)
	exec(wayBack)
	// The way back is idempotent: running it a second time succeeds with no error.
	exec(wayBack)

	ref := emptyStore(t)
	migrateThrough(t, ref, migrations.OutboxKinds)
	if got, want := rowsAsText(t, store, `select kind from outbox_kinds order by kind`), rowsAsText(t, ref, `select kind from outbox_kinds order by kind`); !slices.Equal(got, want) {
		t.Errorf("outbox_kinds right after %d's way back holds %v, want %d's rows, %v", agentMessageKindVersion, got, migrations.OutboxKinds, want)
	}
	if err := queueRowOfKind(store, "agent_message"); !refusedForItsKind(err) {
		t.Errorf("queueing agent_message right after %d's way back: %v; want outbox_kind_fkey to refuse it", agentMessageKindVersion, err)
	}
	if got := rowsAsText(t, store, `select issue from outbox where kind = 'project_controller_publish'`); !slices.Equal(got, []string{"LEGION"}) {
		t.Errorf("publications right after %d's way back = %v, want the queued LEGION publication kept", agentMessageKindVersion, got)
	}
	if got := rowsAsText(t, store, `select issue from outbox where kind = 'task_branch'`); !slices.Equal(got, []string{"LEGION-208"}) {
		t.Errorf("task branches right after %d's way back = %v, want the queued LEGION-208 task branch kept", agentMessageKindVersion, got)
	}
	exec(wayBackOf(t, migrations.OutboxKinds, outboxKindsRelease))
	exec(wayBackOf(t, mergedIntoIssueBaseVersion, "the release that records stacked merges"))
	exec(wayBackOf(t, branchRefusalsVersion, branchRefusalsRelease))
	exec(wayBackOf(t, pullRequestsByTaskVersion, pullRequestsByTaskRelease))
	exec(wayBackOf(t, migrations.TaskCopies, taskCopiesRelease))
	exec(wayBackOf(t, mergedNewWorkVersion, mergedNewWorkRelease))
	blockA, blockB := doneByChecksWayBack(t)
	exec(strings.ReplaceAll(blockA, "<PROJECT>", "LEGION"))
	exec(blockB)

	// The older check cannot accept a queued publication. Remove the index too, so the
	// publication migration can create it again.
	exec(`begin;
delete from outbox where kind = 'project_controller_publish';
drop index if exists outbox_project_controller_publish_project_unique;
delete from schema_version where version = 20261201022639;
commit;`)
	exec(wayBackOf(t, dropMergeHoldsVersion, dropMergeHoldsRelease))
	exec(wayBackOf(t, runRetrosVersion, runRetrosRelease))

	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("roll forward after the rollback: %v", err)
	}
	reapplied := []int{
		runRetrosVersion, dropMergeHoldsVersion, projectControllerPublishVersion,
		doneByChecksVersion, mergedNewWorkVersion, migrations.TaskCopies,
		pullRequestsByTaskVersion, branchRefusalsVersion, mergedIntoIssueBaseVersion,
		migrations.OutboxKinds, agentMessageKindVersion, capPromptVersion, pullRequestsByRepositoryVersion,
		nextChangeFollowsRepoVersion,
	}
	if applied != len(reapplied) {
		t.Errorf("the roll forward applied %d migrations, want %d: %v", applied, len(reapplied), reapplied)
	}
	removed := []string{"agent_message", "cap_prompt", "pull_request_link_read", "pull_request_branch_read", "task_branch", "retro_bound", "project_controller_publish", "close_read", "close_wait_publish", "merge_read"}
	kept := rowsAsText(t, store, `select kind from outbox`)
	slices.Sort(kept)
	want := slices.DeleteFunc(slices.Clone(seeded), func(kind string) bool {
		return slices.Contains(removed, kind)
	})
	slices.Sort(want)
	if !slices.Equal(kept, want) {
		t.Errorf("the outbox after the roll forward holds %v, want %v: every seeded row but the removed kinds %v", kept, want, removed)
	}
	for _, kind := range removed {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Errorf("queue a %s row after the roll forward: %v", kind, err)
		}
	}
	if err := queueRowOfKind(store, "merge_holds_changed"); !refusedForItsKind(err) {
		t.Errorf("queue a merge_holds_changed row after the roll forward: %v; want outbox_kind_fkey to refuse it (23503)", err)
	}
}
