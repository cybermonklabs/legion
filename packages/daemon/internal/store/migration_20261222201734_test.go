package store

import "testing"

const signOffHeadVersion = 20261222201734
const signOffHeadRelease = "the release that records the head a sign-off accepts"

func TestTheSignOffHeadWayBackDoesNotCreditTheOldHeadToANewSignOff(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, signOffHeadVersion-1)
	execAll(t, st, `insert into step_sign_offs (issue, task, kind, place, generation, signed_at)
		values ('LEGION-1', 'default', 'step', 5, 1, now())`)
	if applied := migrateThrough(t, st, signOffHeadVersion); applied != 1 {
		t.Fatalf("the sign-off upgrade applied %d migrations, want 1", applied)
	}
	stored := `select generation::text || ':' || signed_head from step_sign_offs where issue = 'LEGION-1'`
	if got := rowsAsText(t, st, stored); len(got) != 1 || got[0] != "1:" {
		t.Fatalf("the older sign-off reads %q, want generation 1 with no head", got)
	}
	execAll(t, st, `update step_sign_offs set signed_head = 'accepted-head' where issue = 'LEGION-1'`)
	wayBack := wayBackOf(t, signOffHeadVersion, signOffHeadRelease)
	execAll(t, st, wayBack, wayBack)
	if got := columnShape(t, st, "step_sign_offs", "signed_head"); got != "" {
		t.Fatalf("the rolled-back table still has signed_head: %s", got)
	}
	execAll(t, st, `insert into step_sign_offs (issue, task, kind, place, generation, signed_at)
		values ('LEGION-1', 'default', 'step', 5, 2, now())
		on conflict (issue, task, kind, place) do update set generation = excluded.generation, signed_at = excluded.signed_at`)
	if applied := migrateThrough(t, st, signOffHeadVersion); applied != 1 {
		t.Fatalf("the sign-off roll forward applied %d migrations, want 1", applied)
	}
	if got := rowsAsText(t, st, stored); len(got) != 1 || got[0] != "2:" {
		t.Fatalf("the new sign-off reads %q, want generation 2 with no head", got)
	}
}
