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
const agentMessageKindVersion = 20261130084008

// agentMessageKindRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const agentMessageKindRelease = "the release that adds the outbox kind agent_message"

// 20261130084008 writes the outbox's kind check again with agent_message added to the list of
// 20261129041016, so the check admits the kind of every outbox lane and nothing else. The negative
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

// A rollback past 20261126164240_run_retros also passes 20261129041016_drop_merge_holds, and runs
// each migration's way back in newest-first order: 20261130084008, then 20261129041016, then
// 20261126164240. The way back of 20261130084008, the last paragraph of its header
// (migrations.WayBack), deletes each queued agent_message row, writes the kind check again as
// 20261129041016 wrote it, and deletes this version's row; 20261129041016's writes the check again
// with merge_holds_changed and deletes its version row; and 20261126164240's deletes its version
// row, so the roll forward applies 20261126164240, 20261129041016 and then 20261130084008 again,
// and the check ends naming agent_message and refusing merge_holds_changed. The database stands at
// the newest embedded migration with a queued row of every kind its check admits. Right after
// 20261130084008's way back alone, the kind check equals 20261129041016's list. After all three
// ways back and Migrate, every row run_retros's way back does not delete stands but the
// agent_message row, the outbox takes an agent_message row and a retro_bound row, and it refuses a
// merge_holds_changed row.
//
// The negative control: without 20261130084008's way back, Migrate fails on the queued
// agent_message row, as 20261126164240's ADD CONSTRAINT refuses it (SQLSTATE 23514).
func TestTheAgentMessageKindsWayBackLetsARollbackPastTheRunRetrosRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seeded := admittedOutboxKinds(t, store)
	for _, kind := range []string{"agent_message", "retro_bound"} {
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
	migrateThrough(t, ref, dropMergeHoldsVersion)
	if got, want := admittedOutboxKinds(t, store), admittedOutboxKinds(t, ref); !slices.Equal(got, want) {
		t.Errorf("the kind check right after %d's way back admits %v, want %d's list, %v", agentMessageKindVersion, got, dropMergeHoldsVersion, want)
	}
	exec(wayBackOf(t, dropMergeHoldsVersion, dropMergeHoldsRelease))
	exec(wayBackOf(t, runRetrosVersion, runRetrosRelease))

	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("roll forward after all three ways back: %v", err)
	}
	if applied != 3 {
		t.Errorf("the roll forward applied %d migrations, want 3: %d, %d and then %d", applied, runRetrosVersion, dropMergeHoldsVersion, agentMessageKindVersion)
	}
	kept := rowsAsText(t, store, `select kind from outbox`)
	slices.Sort(kept)
	want := slices.DeleteFunc(slices.Clone(seeded), func(kind string) bool { return kind == "agent_message" || kind == "retro_bound" })
	slices.Sort(want)
	if !slices.Equal(kept, want) {
		t.Errorf("the outbox after the roll forward holds %v, want every seeded row but the agent_message and retro_bound rows the ways back delete, %v", kept, want)
	}
	for _, kind := range []string{"agent_message", "retro_bound"} {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Errorf("queue a %s row after the roll forward: %v", kind, err)
		}
	}
	if err := queueRowOfKind(store, "merge_holds_changed"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Errorf("queue a merge_holds_changed row after the roll forward: %v; want the kind check to refuse it", err)
	}
}
