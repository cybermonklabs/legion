package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// kindsAfterTheStateEventsVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const kindsAfterTheStateEventsVersion = 20261128030241

// The merge's union of the state events and the retention end (20261128030241) writes the kind
// check again with every kind of 20261126163320's list, and its version stands above main's state
// events (20261126163320), run retros (20261126164240) and design gate verdict (20261127204213), so
// migrating through it moves the store's schema version (SchemaVersion) past main's design gate
// verdict (20261202111609 stands above 20261129140936 and is the version the first boot announces;
// 20261202111609's file says why). The negative control is the version read before the migration,
// 20261127204213's own. The list before it is main's 20261126164240, which names no retention_end,
// the kind dispatch://INFRA-4730's 20261122154645 adds, so a retention_end row is refused before
// the migration, and no project_controller_publish, the kind main's later 20261201022639 adds,
// which this list names so that a database main migrated with a row of it pending upgrades. A
// row of each of that list's kinds, a state row and a retro_bound among them, pending before the
// migration is kept through it, and once those rows are gone (some kinds hold one row per project
// or issue) every kind, retention_end and project_controller_publish among them, is queued after
// it; a kind that is none is still refused.
func TestTheUnionKindListMovesTheSchemaVersionAboveTheStateEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, kindsAfterTheStateEventsVersion-1)
	if version, err := store.SchemaVersion(ctx); err != nil || version != hashGateVersion {
		t.Fatalf("the schema version before the migration = %d, %v; want main's design gate verdict's %d, the version the earlier daemon announces", version, err, hashGateVersion)
	}
	kinds := []string{
		"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
		"linger_close", "workspace_remove", "issue_branch", "issue_suspend", "check_wake",
		"check_look", "check_bound", "role_message", "phase_ended", "issue_bundle", "issue_release",
		"gated_steps_publish", "claim_release", "hook_prompt", "design_gates_publish", "update_ask",
		"merge_queue_read", "merge_queue_removal", "role_holders_publish", "step_record", "plan_record",
		"conflict_confirm", "merge_forward", "design_changes", "pending_basis_seed", "reparent_seed",
		"merge_holds_changed", "retention_end", "state_change", "state_admission", "state_boot",
		"retro_bound", "project_controller_publish",
	}
	if len(kinds) != 39 {
		t.Fatalf("the list names %d kinds, want the 39 the constraint names", len(kinds))
	}
	queue := func(kind string) error {
		issue := "LEGION-208"
		if strings.HasPrefix(kind, "state_") {
			issue = "LEGION"
		}
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, '{}', 0, now(), '')`, kind, issue)
		return err
	}
	if err := queue("retention_end"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a retention_end row before the migration = %v, want main's run retros list to refuse it", err)
	}
	mains := slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool {
		return kind == "retention_end" || kind == "project_controller_publish"
	})
	for _, kind := range mains {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row before the migration: %v", kind, err)
		}
	}
	migrateThrough(t, store, kindsAfterTheStateEventsVersion)
	if version, err := store.SchemaVersion(ctx); err != nil || version != kindsAfterTheStateEventsVersion {
		t.Fatalf("the schema version after the migration = %d, %v; want %d, above main's design gate verdict's", version, err, kindsAfterTheStateEventsVersion)
	}
	for _, kind := range mains {
		var pending int
		if err := store.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1`, kind).Scan(&pending); err != nil {
			t.Fatalf("count the %s rows the migration left: %v", kind, err)
		}
		if pending != 1 {
			t.Fatalf("%s rows after the migration = %d, want the one queued before it kept", kind, pending)
		}
	}
	if _, err := store.Pool().Exec(ctx, `delete from outbox`); err != nil {
		t.Fatalf("clear the rows kept through the migration: %v", err)
	}
	for _, kind := range kinds {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row after the migration: %v", kind, err)
		}
	}
	if err := queue("quiesce"); err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a row of a kind that is none = %v, want the constraint to refuse it", err)
	}
}
