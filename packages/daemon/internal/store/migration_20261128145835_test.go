package store

import (
	"slices"
	"testing"
)

func TestThePodWakeBackstopClaimMigrationKeysAnOpenBackstopByItsClaim(t *testing.T) {
	t.Parallel()
	const version = 20261128145835
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	const oldArm = `insert into pod_wake_backstops (project, issue, role, due_at)
		values ('legion', 'LEGION-208', 'tester', now()) on conflict do nothing`
	insert := func(sql string, args ...any) int64 {
		t.Helper()
		tag, err := st.Pool().Exec(ctx, sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		return tag.RowsAffected()
	}
	insert(oldArm)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, `select claim from pod_wake_backstops`); !slices.Equal(got, []string{"legion-legion-legion-208-tester"}) {
		t.Fatalf("backfilled claims = %q, want the tester's token", got)
	}
	if _, err := st.Pool().Exec(ctx, oldArm); err == nil {
		t.Fatal("the new schema accepted a backstop without a claim")
	}
	const tokenArm = `insert into pod_wake_backstops (project, issue, role, claim, due_at)
		values ('legion', 'LEGION-208', 'tester', $1, now()) on conflict do nothing`
	if _, err := st.Pool().Exec(ctx, tokenArm, ""); err == nil {
		t.Fatal("the new schema accepted an empty claim")
	}
	if got := insert(tokenArm, "legion-legion-legion-208-tester-2"); got != 1 {
		t.Fatalf("second claim of the tester role inserted %d backstops, want 1", got)
	}
	if got := insert(tokenArm, "legion-legion-legion-208-tester-2"); got != 0 {
		t.Fatalf("repeat arm inserted %d backstops, want 0", got)
	}
	newest := rowsAsText(t, st, `select max(id)::text from pod_wake_backstops where not fired`)

	if _, err := st.Pool().Exec(ctx, wayBackOf(t, version, "the claim of each backstop")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `select claim from pod_wake_backstops`); err == nil {
		t.Fatal("the claim column still exists after rollback")
	}
	if got := rowsAsText(t, st, `select id::text from pod_wake_backstops where not fired`); !slices.Equal(got, newest) {
		t.Fatalf("open backstops after rollback = %v, want only the newest open backstop", got)
	}
	if got := insert(oldArm); got != 0 {
		t.Fatalf("legacy arm inserted %d duplicate backstops after rollback, want 0", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, `select claim from pod_wake_backstops`); !slices.Equal(got, []string{"legion-legion-legion-208-tester"}) {
		t.Fatalf("backstop claims after roll-forward = %q, want only the tester's token", got)
	}
}
