package store

import (
	"context"
	"strings"
	"testing"
)

// A phase-ended row was the message the daemon published to the role whose phase a CI-red
// transition ended (record.PhaseEnded, whose producer the change that added migration
// 20261119003157 removed; that migration keeps the kind in the constraint and deletes the rows
// still queued). The outbox refuses a kind its constraint does not name, so the row the workflow
// wrote then could not be queued before 0066, and the transaction that wrote it — the one that sent
// the work back to implementing — would have failed with it: the negative control is that refusal,
// read before the migration. After it the row is queued, and so is every kind the constraint still
// names, since the migration rewrites the list whole and a kind left out would stop its own
// effect. A kind that is none is still refused.
//
// The reading after the upgrade is of the final schema: Store.Migrate applies every remaining
// migration. Later migrations rewrite the kind list and then store it in outbox_kinds, so this
// loop holds the final kind set, not 0066 in isolation. The refusal before the upgrade holds the
// schema through 0065.
func TestTheOutboxTakesThePhaseEndedKindWith0066(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, 65)
	queue := func(kind string) error {
		_, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind)
		return err
	}
	err := queue("phase_ended")
	if err == nil || !strings.Contains(err.Error(), "outbox_kind_check") {
		t.Fatalf("queueing a phase_ended row before 0066 = %v, want the kind constraint to refuse it: it is the row the migration exists for", err)
	}
	t.Logf("before the migration the phase-ended row is refused: %v", err)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the phase-ended kind: %v", err)
	}
	for _, kind := range []string{
		"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
		"linger_close", "workspace_remove", "issue_branch", "issue_suspend", "check_wake",
		"check_look", "check_bound", "role_message", "phase_ended", "issue_bundle", "issue_release",
		"gated_steps_publish",
	} {
		if err := queue(kind); err != nil {
			t.Fatalf("queue a %s row after 0066: %v", kind, err)
		}
	}
	t.Logf("after the migrations the outbox takes all eighteen kinds the schema ends with, phase_ended among them")
	if err := queue("quiesce"); !refusedForItsKind(err) {
		t.Fatalf("queueing a row of a kind that is none = %v, want the outbox kinds' foreign key to refuse it (23503)", err)
	}
}
