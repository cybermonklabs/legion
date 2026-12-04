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
// outbox lanes and the close wait, and the foreign key outbox_kind_fkey holds outbox.kind to it.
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
	var lanes []string
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			lanes = append(lanes, string(kind))
		}
	}
	for _, kind := range verifyingOutboxKinds {
		lanes = append(lanes, string(kind))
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

// A rollback past 20261126164240_run_retros undoes the held task first, then the agent-message
// kind, which removes queued agent_message rows and deletes agent_message from outbox_kinds.
// Undo the phase step key before the outbox-kinds rollback restores outbox_kind_check from
// the remaining rows. Then undo the stacked merge record, branch refusals, pull requests by task,
// task copies, merged new work and done by checks. Controller publication cleanup removes the
// queued publication, its partial unique index and its version row. The merge-holds and
// run-retros ways back can then restore their older checks.
//
// Roll-forward runs every rolled-back migration again. outbox_kinds holds every seeded kind and
// still refuses merge_holds_changed. Only the rows removed by the rollback are gone.
func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seeded := rowsAsText(t, store, `select kind from outbox_kinds order by kind`)
	for _, kind := range []string{"agent_message", "task_branch", "retro_bound", "project_controller_publish", "close_read", "close_wait_publish", "merge_read"} {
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
	exec(wayBackOf(t, taskHeldVersion, taskHeldRelease))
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
	exec(wayBackOf(t, phaseStepKeyVersion, phaseStepKeyRelease))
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
		migrations.OutboxKinds, phaseStepKeyVersion, agentMessageKindVersion, taskHeldVersion,
	}
	if applied != len(reapplied) {
		t.Errorf("the roll forward applied %d migrations, want %d: %v", applied, len(reapplied), reapplied)
	}
	removed := []string{"agent_message", "task_branch", "retro_bound", "project_controller_publish", "close_read", "close_wait_publish", "merge_read"}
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
