package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// agentMessageKindVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const agentMessageKindVersion = 20261201150008

// agentMessageKindRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const agentMessageKindRelease = "the release that adds the outbox kind agent_message"

// 20261201150008 writes the outbox's kind check again with agent_message added to the list of
// 20261201022639, so the check admits the kind of every outbox lane and nothing else. The negative
// control is the agent_message row queued before the migration, which the check refuses, and a
// row of a kind no lane holds, which it refuses after.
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
	if got, want := slices.Sorted(slices.Values(admittedOutboxKinds(t, store))), slices.Compact(slices.Sorted(slices.Values(lanes))); !slices.Equal(got, want) {
		t.Errorf("the kind check after the migration admits %v, want the kinds of every outbox lane, %v", got, want)
	}
	if err := queueRowOfKind(store, "agent_message"); err != nil {
		t.Errorf("an agent_message row after the migration: %v; want it queued", err)
	}
	if err := queueRowOfKind(store, "merge_queue_publish"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Errorf("a merge_queue_publish row after the migration: %v; want the kind check to refuse a kind no lane holds", err)
	}
}

// A rollback past 20261126164240_run_retros first runs the way back of 20261201150008. It
// deletes each queued agent_message row, restores 20261201022639's check and keeps its queued
// project_controller_publish row. Before 20261129041016's way back restores an older check,
// remove the queued publication, its partial unique index and 20261201022639's version row.
// Migrate then applies 20261126164240, 20261129041016, 20261201022639 and 20261201150008
// again, in that order. The final check takes both new kinds and retro_bound but refuses
// merge_holds_changed. The roll forward keeps all the seeded rows
// except the three removed during rollback.
//
// The negative control: without 20261201150008's way back, 20261129041016's way back fails on the
// queued agent_message row, even after removing the publication row (SQLSTATE 23514).
func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seeded := admittedOutboxKinds(t, store)
	for _, kind := range []string{"agent_message", "retro_bound", "project_controller_publish"} {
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
	migrateThrough(t, ref, projectControllerPublishVersion)
	if got, want := admittedOutboxKinds(t, store), admittedOutboxKinds(t, ref); !slices.Equal(got, want) {
		t.Errorf("the kind check right after %d's way back admits %v, want %d's list, %v", agentMessageKindVersion, got, projectControllerPublishVersion, want)
	}
	if got := rowsAsText(t, store, `select issue from outbox where kind = 'project_controller_publish'`); !slices.Equal(got, []string{"LEGION"}) {
		t.Errorf("publications right after %d's way back = %v, want the queued LEGION publication kept", agentMessageKindVersion, got)
	}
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
	if applied != 4 {
		t.Errorf("the roll forward applied %d migrations, want 4: %d, %d, %d and then %d",
			applied, runRetrosVersion, dropMergeHoldsVersion, projectControllerPublishVersion, agentMessageKindVersion)
	}
	kept := rowsAsText(t, store, `select kind from outbox`)
	slices.Sort(kept)
	want := slices.DeleteFunc(slices.Clone(seeded), func(kind string) bool {
		return kind == "agent_message" || kind == "retro_bound" || kind == "project_controller_publish"
	})
	slices.Sort(want)
	if !slices.Equal(kept, want) {
		t.Errorf("the outbox after the roll forward holds %v, want every seeded row but the agent_message, retro_bound and project_controller_publish rows removed during rollback, %v", kept, want)
	}
	for _, kind := range []string{"agent_message", "retro_bound", "project_controller_publish"} {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Errorf("queue a %s row after the roll forward: %v", kind, err)
		}
	}
	if err := queueRowOfKind(store, "merge_holds_changed"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Errorf("queue a merge_holds_changed row after the roll forward: %v; want the kind check to refuse it", err)
	}
}
