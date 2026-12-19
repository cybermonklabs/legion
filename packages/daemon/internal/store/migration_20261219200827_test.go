package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// leftEditsRemovedVersion is 20261219200827_claim_left_edits_removed.
const leftEditsRemovedVersion = 20261219200827

// The upgrade drops claims.left_edits and keeps every claim as it stood. One claim is seeded with a
// record of the commits a stale working copy's update left its edits in, as the release before
// writes it, and one with none, the control; both read after the upgrade with the state and session
// they had, through the store's own read too, and a claim write and read go on. The way back adds
// the column back as 20261128034924_claim_left_edits made it, nullable with no default and null on
// every claim, and the upgrade applied again drops it again.
func TestTheUpgradeDropsTheLeftEditsRecordAndKeepsEveryClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, leftEditsRemovedVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, left_edits)
		select token, 'legion', 'LEGION-2', 'LEGION-2', role, 1, 'queued', 'ses_' || role, 'ses_' || role || '.jsonl',
			0, 0, 0, 0, edits::jsonb
		from (values ('legion-legion-legion-2-implementer', 'implementer',
				'{"commits":["c45ff7e33d4899a2b99db849241fe128115021b0"],"at":"2026-12-19T10:00:00Z","delivery":"outbox:41"}'),
			('legion-legion-legion-2-tester', 'tester', null)) seed(token, role, edits)`)
	if got := rowsAsText(t, st, `select token from claims where left_edits is not null`); !reflect.DeepEqual(got,
		[]string{"legion-legion-legion-2-implementer"}) {
		t.Fatalf("before the upgrade the claims holding a record are %q, want the implementer's alone: the fixture is not the old shape", got)
	}

	if applied := migrateThrough(t, st, leftEditsRemovedVersion); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want 1", applied)
	}

	const column = `select column_name::text || ' ' || data_type::text || ' ' || is_nullable::text || ' ' ||
		coalesce(column_default::text, 'no default') from information_schema.columns
		where table_schema = current_schema() and table_name = 'claims' and column_name = 'left_edits'`
	if left := rowsAsText(t, st, column); len(left) != 0 {
		t.Fatalf("after the upgrade the claims table still has the column %q", left)
	}
	const claims = `select token || ' ' || state || ' ' || session || ' ' || session_file from claims order by token`
	want := []string{
		"legion-legion-legion-2-implementer queued ses_implementer ses_implementer.jsonl",
		"legion-legion-legion-2-tester queued ses_tester ses_tester.jsonl",
	}
	if got := rowsAsText(t, st, claims); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims are %q, want %q", got, want)
	}
	for _, token := range []claim.Token{"legion-legion-legion-2-implementer", "legion-legion-legion-2-tester"} {
		if c, found, err := st.ReadClaim(ctx, token); err != nil || !found || c.Session != "ses_"+string(c.Role) {
			t.Fatalf("the store reads %s as %+v (found %t, error %v), want the claim with its session", token, c, found, err)
		}
	}
	written := tmuxClaim("legion-LEGION-209-implementer")
	if err := st.PutClaim(ctx, written); err != nil {
		t.Fatalf("write a claim after the upgrade: %v", err)
	}
	if _, found, err := st.ReadClaim(ctx, written.Token); err != nil || !found {
		t.Fatalf("read the claim written after the upgrade: found %t, error %v", found, err)
	}

	if err := runWayBack(t, st, wayBackOf(t, leftEditsRemovedVersion, "the left edits record's removal")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"left_edits jsonb YES no default"}) {
		t.Fatalf("after the way back the column is %q, want left_edits nullable jsonb with no default", got)
	}
	if held := rowsAsText(t, st, `select token from claims where left_edits is not null`); len(held) != 0 {
		t.Fatalf("after the way back the claims %q hold a record, want null on every claim", held)
	}
	if got := rowsAsText(t, st, `select token from claims order by token`); !reflect.DeepEqual(got, []string{
		"legion-LEGION-209-implementer", "legion-legion-legion-2-implementer", "legion-legion-legion-2-tester",
	}) {
		t.Fatalf("after the way back the claims are %q, want the three written", got)
	}

	if applied := migrateThrough(t, st, leftEditsRemovedVersion); applied != 1 {
		t.Fatalf("the upgrade after the way back applied %d migrations, want 1", applied)
	}
	if left := rowsAsText(t, st, column); len(left) != 0 {
		t.Fatalf("after the upgrade applied again the claims table still has the column %q", left)
	}
}
