package store

import (
	"context"
	"strings"
	"testing"
)

const leakCheckCauseVersion = 20261112180548

func TestTheLeakCheckCauseMigrationGivesEveryStoredClaimNoCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, leakCheckCauseVersion-1)

	const token = "legion-LEGION-210-implementer"
	if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, '', '', 'failed',
		'launch failures ran out: tmux refused the window', 3, 0, 0, 0)`, token); err != nil {
		t.Fatalf("record %s before the migration: %v", token, err)
	}
	_, err := store.Pool().Exec(ctx, "update claims set leak_check_cause = 'x'")
	if err == nil || !strings.Contains(err.Error(), "leak_check_cause") {
		t.Fatalf("writing leak_check_cause before the migration = %v, want the column to be unknown", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the leak-check cause: %v", err)
	}

	var cause string
	if err := store.Pool().QueryRow(ctx,
		"select leak_check_cause from claims where token = $1", token,
	).Scan(&cause); err != nil {
		t.Fatalf("read %s after the migration: %v", token, err)
	}
	if cause != "" {
		t.Errorf("the stored claim reads the leak-check cause %q after the migration, want none", cause)
	}
}
