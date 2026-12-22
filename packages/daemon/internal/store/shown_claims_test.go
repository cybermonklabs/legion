package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// A whole answer includes live claims and over claims only while their tree is open or lingers. A
// claim is over once it is queued and its issue left the workflow (claims.over), and a claim of an
// issue the store holds no row of is never over, so the closed operator tree's issue has a done row
// here. A linger ending at the snapshot's time has already ended.
func TestShownClaimsKeepsOnlyOpenAndLingeringTrees(t *testing.T) {
	t.Parallel()
	const seed = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
 ('LEGION-1', 'LEGION-1', 'legion', 'open', 'implementing', 0, 'in_progress', '1', 0, null),
 ('LEGION-2', 'LEGION-2', 'legion', 'lingering', 'done', 0, 'done', '2', 0, '2026-12-11 00:00:01+00'),
 ('LEGION-3', 'LEGION-3', 'legion', 'ended', 'done', 0, 'done', '3', 0, '2026-12-10 23:59:59+00'),
 ('LEGION-4', 'LEGION-4', 'legion', 'boundary', 'done', 0, 'done', '4', 0, '2026-12-11 00:00:00+00'),
 ('LEGION-5', 'LEGION-5', 'legion', 'slotted', 'done', 0, 'done', '5', 0, null),
 ('LEGION-6', 'LEGION-1', 'legion', 'carried child', 'done', 0, 'done', '6', 0, null),
 ('LEGION-8', 'LEGION-8', 'legion', 'closed operator tree', 'done', 0, 'done', '8', 0, null);
insert into slots (issue, index, admitted_at) values ('LEGION-1', 0, now()), ('LEGION-5', 1, now());
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', 'LEGION-7', 1, 'operator', false, null),
 ('legion', 'LEGION-8', 1, 'operator', true, now());
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('token-1-live', 'legion', 'LEGION-1', 'LEGION-1', 'architect', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-1-queued', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-2-over', 'legion', 'LEGION-2', 'LEGION-2', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-3-over', 'legion', 'LEGION-3', 'LEGION-3', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-4-over', 'legion', 'LEGION-4', 'LEGION-4', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-5-over', 'legion', 'LEGION-5', 'LEGION-5', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-6-carried', 'legion', 'LEGION-3', 'LEGION-6', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-7-operator', 'legion', 'LEGION-7', 'LEGION-7', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-8-closed', 'legion', 'LEGION-8', 'LEGION-8', 'tester', 0, '', '', 'queued', 0, 0, 0, 0);
analyze claims; analyze issues;`
	f := newPlanFixture(t, pgplan.HistoryFixture, seed)
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	want := []claim.Token{"token-1-live", "token-1-queued", "token-2-over", "token-5-over", "token-6-carried", "token-7-operator"}
	all, err := f.st.ShownClaims(ctx, "legion", "legion", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := tokensOf(all); !slices.Equal(got, want) {
		t.Fatalf("shown claims = %v, want %v", got, want)
	}
	var paged []claim.Token
	var after claim.Token
	for {
		page, more, err := f.st.ShownClaimsPage(ctx, "legion", "legion", now, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > 0 {
			after = page[len(page)-1].Token
			paged = append(paged, after)
		}
		if !more {
			break
		}
	}
	if !slices.Equal(paged, want) {
		t.Fatalf("paged claims = %v, want %v", paged, want)
	}
	f.meter.Reset()
	before, err := f.st.projectClaimsForTest(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	beforeStatements := f.meter.Statements()
	if len(before) != pgplan.FixtureRetired+9 || len(beforeStatements) != 1 || len(beforeStatements[0].Measured) != 2 {
		t.Fatalf("baseline enumerated %d claims in %d statements; want %d in one measured statement",
			len(before), len(beforeStatements), pgplan.FixtureRetired+9)
	}
	f.meter.Reset()
	afterClaims, err := f.st.ShownClaims(ctx, "legion", "legion", now)
	if err != nil {
		t.Fatal(err)
	}
	afterStatements := f.meter.Statements()
	if len(afterClaims) != len(want) || len(afterStatements) != 1 || len(afterStatements[0].Measured) != 2 {
		t.Fatalf("shown read enumerated %d claims in %d statements; want %d in one measured statement",
			len(afterClaims), len(afterStatements), len(want))
	}
	for i, measured := range beforeStatements[0].Measured {
		after := afterStatements[0].Measured[i]
		if measured.Form != after.Form {
			t.Fatalf("plan forms differ: %s and %s", measured.Form, after.Form)
		}
		t.Logf("%s plan: project-history read returned %d claims and read %d claim rows; shown read returned %d and read %d",
			measured.Form, len(before), measured.RowsRead, len(afterClaims), after.RowsRead)
	}
}
