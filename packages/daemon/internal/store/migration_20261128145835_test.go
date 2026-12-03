package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// An old writer can arm a backstop on either side of the upgrade. A new writer should see
// the first backstop as already armed, and its cancel should leave the other role's row alone.
func TestOldAndNewBackstopWritersShareTheMigratedTable(t *testing.T) {
	t.Parallel()
	const version = 20261128145835
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	legacyArm(t, st, claim.RoleTester)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	legacyArm(t, st, claim.RoleImplementer)
	tester, err := claim.NewToken("legion", rootIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
		Claim: tester, Role: claim.RoleTester, ArmedAt: now, DueAt: now}); err != nil {
		t.Fatalf("arm the tester's backstop again: %v", err)
	}
	const open = `select role || ':' || claim from pod_wake_backstops where not fired order by role, id`
	if got := rowsAsText(t, st, open); !slices.Equal(got, []string{"implementer:", "tester:"}) {
		t.Fatalf("open backstops after both writers = %q, want one unnamed backstop per role", got)
	}
	if err := st.CancelPodBackstopsOf(ctx, "legion", rootIssue, tester, claim.RoleTester); err != nil {
		t.Fatalf("cancel the old writer's tester backstop: %v", err)
	}
	if got := rowsAsText(t, st, open); !slices.Equal(got, []string{"implementer:"}) {
		t.Fatalf("open backstops after cancelling the tester's = %q, want the implementer's alone", got)
	}
}

// legacyArm is the previous release's insert, with no claim column.
func legacyArm(t *testing.T, st *Store, role claim.Role) {
	t.Helper()
	tag, err := st.Pool().Exec(t.Context(), `insert into pod_wake_backstops (project, issue, role, release_id, armed_at, due_at)
		values ('legion', $1, $2, 0, now(), now()) on conflict do nothing`, rootIssue, role)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the old writer's %s insert affected %d rows (%v), want one", role, tag.RowsAffected(), err)
	}
}

func TestTheBackstopWayBackKeepsTheNewestOpenRowPerRole(t *testing.T) {
	t.Parallel()
	const version = 20261128145835
	const keyed = claim.Token("legion-legion-legion-208-tester-2")
	for _, withKeyed := range []bool{false, true} {
		name := "only role tokens"
		if withKeyed {
			name = "a keyed claim beside a role token"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := migratedStore(t)
			legacyArm(t, st, claim.RoleTester)
			legacyArm(t, st, claim.RoleImplementer)
			if withKeyed {
				now := time.Now().UTC()
				if err := st.ArmPodBackstop(ctx, PodWakeBackstop{Project: "legion", Issue: rootIssue,
					Claim: keyed, Role: claim.RoleTester, ArmedAt: now, DueAt: now}); err != nil {
					t.Fatal(err)
				}
				if got := rowsAsText(t, st, `select claim from pod_wake_backstops where role = 'tester' order by id`); !slices.Equal(got, []string{"", string(keyed)}) {
					t.Fatalf("tester backstops = %q, want the role's own and the keyed claim", got)
				}
			}
			newest := rowsAsText(t, st, `select max(id)::text from pod_wake_backstops where not fired group by role order by role`)

			if _, err := st.Pool().Exec(ctx, wayBackOf(t, version, "the claim of each backstop")); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `select claim from pod_wake_backstops`); err == nil {
				t.Fatal("the claim column still exists after rollback")
			}
			if got := rowsAsText(t, st, `select id::text from pod_wake_backstops where not fired order by role`); !slices.Equal(got, newest) {
				t.Fatalf("open backstops after rollback = %v, want the newest of each role, %v", got, newest)
			}
			tag, err := st.Pool().Exec(ctx, `insert into pod_wake_backstops (project, issue, role, due_at)
				values ('legion', $1, 'tester', now()) on conflict do nothing`, rootIssue)
			if err != nil || tag.RowsAffected() != 0 {
				t.Fatalf("legacy arm after rollback inserted %d rows (%v), want no duplicate", tag.RowsAffected(), err)
			}
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if got := rowsAsText(t, st, `select claim from pod_wake_backstops where not fired`); !slices.Equal(got, []string{"", ""}) {
				t.Fatalf("backstop claims after roll-forward = %q, want one unnamed claim per role", got)
			}
		})
	}
}
