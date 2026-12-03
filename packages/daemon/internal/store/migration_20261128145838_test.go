package store

import "testing"

func TestAWorkspaceDeclinesRecipientSurvivesMigrationAndRollsBack(t *testing.T) {
	t.Parallel()
	const version = 20261128145838
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	if _, err := st.Pool().Exec(ctx, `insert into idle_release_declines
		(project, issue, declined_at, checked_at, role, reason, head, commits)
		values ('legion', 'LEGION-208', now(), now(), 'implementer', 'unpushed_work', 'kept-head', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertDecline := func(want string) {
		t.Helper()
		var recipient, head string
		var commits int
		if err := st.Pool().QueryRow(ctx, `select claim, head, commits from idle_release_declines`).Scan(&recipient, &head, &commits); err != nil {
			t.Fatalf("read migrated decline: %v", err)
		}
		if recipient != want || head != "kept-head" || commits != 1 {
			t.Fatalf("migrated decline = recipient %q, head %q, commits %d; want %q and unchanged work", recipient, head, commits, want)
		}
	}
	assertDecline("")
	const recipient = "legion-legion-legion-208-tester"
	if _, err := st.Pool().Exec(ctx, `update idle_release_declines set claim = $1`, recipient); err != nil {
		t.Fatal(err)
	}
	assertDecline(recipient)
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, version, "the workspace decline recipient")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `select claim from idle_release_declines`); err == nil {
		t.Fatal("the decline's recipient column still exists after rollback")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	assertDecline("")
}
