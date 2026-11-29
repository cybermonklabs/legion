package store

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// agentMessageKindVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const agentMessageKindVersion = 20261129042008

// agentMessageKindRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const agentMessageKindRelease = "the release that adds the outbox kind agent_message"

// admittedOutboxKinds is every kind the outbox's kind check on store admits, read off the check
// itself (pg_get_constraintdef), in the check's order.
func admittedOutboxKinds(t *testing.T, store *Store) []string {
	t.Helper()
	var check string
	if err := store.pool.QueryRow(context.Background(), `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'outbox'::regclass and conname = 'outbox_kind_check'`).Scan(&check); err != nil {
		t.Fatalf("read the outbox's kind check: %v", err)
	}
	var kinds []string
	for _, kind := range regexp.MustCompile(`'([a-z_]+)'::`).FindAllStringSubmatch(check, -1) {
		kinds = append(kinds, kind[1])
	}
	return kinds
}

// 20261129042008 writes the outbox's kind check again with agent_message added to the list of
// 20261126164240, so the check admits the kind of every outbox lane and nothing else. The negative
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

// A rollback past 20261126164240_run_retros runs that migration's way back, which deletes its
// version row, so the roll forward applies its list again, which names no agent_message. The way
// back of 20261129042008, the last paragraph of its header (migrations.WayBack), runs before it:
// it deletes each queued agent_message row and this version's row, so the roll forward applies
// 20261126164240 and then 20261129042008 again, and the check ends naming agent_message. The
// database stands at the newest embedded migration with a queued row of every kind its check
// admits. After both ways back and Migrate, every row run_retros's way back does not delete
// stands but the agent_message row, and the outbox takes an agent_message row and a retro_bound
// row.
//
// The negative control: without 20261129042008's way back, Migrate fails on the queued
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
	exec(wayBackOf(t, runRetrosVersion, runRetrosRelease))

	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("roll forward after both ways back: %v", err)
	}
	if applied != 2 {
		t.Errorf("the roll forward applied %d migrations, want 2: %d and then %d", applied, runRetrosVersion, agentMessageKindVersion)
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
}
