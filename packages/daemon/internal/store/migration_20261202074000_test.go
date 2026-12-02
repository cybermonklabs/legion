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
const agentMessageKindVersion = 20261202074000

// agentMessageKindRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const agentMessageKindRelease = "the release that adds the outbox kind agent_message"

// 20261202074000 writes the outbox's kind check again with agent_message added to the list of
// 20261202072600, so the check admits exactly the kinds of the outbox lanes and the close wait.
// The negative controls are an agent_message row before the migration and a retired kind after
// it; the check refuses both.
func TestMigrationOutboxKindsWithTheAgentMessage(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, agentMessageKindVersion-1)
	if err := queueRowOfKind(store, "agent_message"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("an agent_message row queued before the migration: %v; want the kind check to refuse it", err)
	}
	before := admittedOutboxKinds(t, store)

	migrateThrough(t, store, agentMessageKindVersion)

	if got, want := admittedOutboxKinds(t, store), append(slices.Clone(before), "agent_message"); !slices.Equal(got, want) {
		t.Errorf("the kind check after the migration admits %v, want %v: the list before it with agent_message added", got, want)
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
	if got, want := slices.Sorted(slices.Values(admittedOutboxKinds(t, store))), slices.Compact(slices.Sorted(slices.Values(lanes))); !slices.Equal(got, want) {
		t.Errorf("the kind check after the migration admits %v, want the lane and close-wait kinds, %v", got, want)
	}
	if err := queueRowOfKind(store, "agent_message"); err != nil {
		t.Errorf("an agent_message row after the migration: %v; want it queued", err)
	}
	if err := queueRowOfKind(store, "merge_queue_publish"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Errorf("a merge_queue_publish row after the migration: %v; want the kind check to refuse a kind no lane holds", err)
	}
}

// A rollback past 20261126164240_run_retros starts with the agent-message way back, which removes
// queued agent_message rows and restores the task copies' list. The task copies, merged-new-work
// and done-by-checks ways back remove their own queued kinds, then the controller publication
// cleanup removes the queued publication, its partial unique index and its version row. The
// merge-holds and run-retros ways back can then restore their older checks.
//
// Roll-forward runs all seven migrations again. The final check admits each seeded kind and still
// refuses merge_holds_changed. Only the rows removed by the rollback are gone.
func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seeded := admittedOutboxKinds(t, store)
	for _, kind := range []string{"agent_message", "task_branch", "retro_bound", "project_controller_publish", "close_read", "close_wait_publish", "merge_read"} {
		if !slices.Contains(seeded, kind) {
			t.Fatalf("the newest kind check admits %v, want %s among them", seeded, kind)
		}
	}
	for _, kind := range seeded {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Fatalf("queue the %s row the newest kind check admits: %v", kind, err)
		}
	}

	exec := func(block string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("%s: %v", block, err)
		}
	}
	exec(wayBackOf(t, agentMessageKindVersion, agentMessageKindRelease))
	ref := emptyStore(t)
	migrateThrough(t, ref, migrations.TaskCopies)
	if got, want := admittedOutboxKinds(t, store), admittedOutboxKinds(t, ref); !slices.Equal(got, want) {
		t.Errorf("the kind check right after %d's way back admits %v, want %d's list, %v", agentMessageKindVersion, got, migrations.TaskCopies, want)
	}
	if got := rowsAsText(t, store, `select issue from outbox where kind = 'project_controller_publish'`); !slices.Equal(got, []string{"LEGION"}) {
		t.Errorf("publications right after %d's way back = %v, want the queued LEGION publication kept", agentMessageKindVersion, got)
	}
	if got := rowsAsText(t, store, `select issue from outbox where kind = 'task_branch'`); !slices.Equal(got, []string{"LEGION-208"}) {
		t.Errorf("task branches right after %d's way back = %v, want the queued LEGION-208 task branch kept", agentMessageKindVersion, got)
	}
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
	reapplied := []int{runRetrosVersion, dropMergeHoldsVersion, projectControllerPublishVersion, doneByChecksVersion, mergedNewWorkVersion, migrations.TaskCopies, agentMessageKindVersion}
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
	if err := queueRowOfKind(store, "merge_holds_changed"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Errorf("queue a merge_holds_changed row after the roll forward: %v; want the kind check to refuse it", err)
	}
}
