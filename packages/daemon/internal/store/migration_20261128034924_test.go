package store

import (
	"context"
	"strings"
	"testing"
)

// leftEditsVersion is 20261128034924_claim_left_edits.
const leftEditsVersion = 20261128034924

// The migration adds claims.left_edits, null on every claim the table already holds: a claim no
// adoption left edits for. A write of the column before it is refused, which shows that the
// fixture is the schema before it. 20261219200827_claim_left_edits_removed drops the column again
// (TestTheUpgradeDropsTheLeftEditsRecordAndKeepsEveryClaim).
func TestTheLeftEditsMigrationGivesEveryStoredClaimNoRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, leftEditsVersion-1)

	const token = "legion-LEGION-213-implementer"
	if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-213', 'LEGION-213', 'implementer', 1, '', '', 'idle', '', 0, 0, 0, 0)`, token); err != nil {
		t.Fatalf("record %s before the migration: %v", token, err)
	}
	_, err := store.Pool().Exec(ctx, `update claims set left_edits = '{}'::jsonb`)
	if err == nil || !strings.Contains(err.Error(), "left_edits") {
		t.Fatalf("writing left_edits before the migration = %v, want the column to be unknown", err)
	}

	if applied := migrateThrough(t, store, leftEditsVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want 1", applied)
	}

	var null bool
	if err := store.Pool().QueryRow(ctx, "select left_edits is null from claims where token = $1", token).Scan(&null); err != nil {
		t.Fatalf("read the column after the migration: %v", err)
	}
	if !null {
		t.Error("the stored claim holds a record after the migration, want null")
	}
}
