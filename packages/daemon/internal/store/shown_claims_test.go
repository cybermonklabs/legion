package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// A whole answer includes live claims, and retired claims only while their tree is open. A root
// that left the workflow, parked or closed, shows its tree's retired claims no longer, unless a todo
// waits to re-admit it or it holds a slot.
func TestShownClaimsKeepsOnlyOpenTrees(t *testing.T) {
	t.Parallel()
	const seed = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('LEGION-1', 'LEGION-1', 'legion', 'open', 'implementing', 0, 'in_progress', '1', 0),
 ('LEGION-2', 'LEGION-2', 'legion', 'parked', 'done', 0, 'backlog', '2', 0),
 ('LEGION-3', 'LEGION-3', 'legion', 'closed', 'done', 0, 'done', '3', 0),
 ('LEGION-4', 'LEGION-4', 'legion', 'readmitted', 'done', 0, 'todo', '4', 0),
 ('LEGION-5', 'LEGION-5', 'legion', 'slotted', 'done', 0, 'done', '5', 0),
 ('LEGION-6', 'LEGION-1', 'legion', 'carried child', 'done', 0, 'done', '6', 0);
insert into slots (issue, index, admitted_at) values ('LEGION-1', 0, now()), ('LEGION-5', 1, now());
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', 'LEGION-7', 1, 'operator', false, null),
 ('legion', 'LEGION-8', 1, 'operator', true, now());
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('token-1-live', 'legion', 'LEGION-1', 'LEGION-1', 'architect', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-1-retired', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-2-retired', 'legion', 'LEGION-2', 'LEGION-2', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-3-retired', 'legion', 'LEGION-3', 'LEGION-3', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-4-retired', 'legion', 'LEGION-4', 'LEGION-4', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-5-retired', 'legion', 'LEGION-5', 'LEGION-5', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-6-carried', 'legion', 'LEGION-3', 'LEGION-6', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-7-operator', 'legion', 'LEGION-7', 'LEGION-7', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-8-closed', 'legion', 'LEGION-8', 'LEGION-8', 'tester', 0, '', '', 'retired', 0, 0, 0, 0);
analyze claims; analyze issues;`
	f := newPlanFixture(t, pgplan.HistoryFixture, seed)
	ctx := context.Background()
	want := []claim.Token{"token-1-live", "token-1-retired", "token-4-retired", "token-5-retired", "token-6-carried", "token-7-operator"}
	all, err := f.st.ShownClaims(ctx, "legion", "legion")
	if err != nil {
		t.Fatal(err)
	}
	if got := tokensOf(all); !slices.Equal(got, want) {
		t.Fatalf("shown claims = %v, want %v", got, want)
	}
	var paged []claim.Token
	var after claim.Token
	for {
		page, more, err := f.st.ShownClaimsPage(ctx, "legion", "legion", after, 1)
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
	before, err := f.st.EveryClaimOfProject(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	beforeStatements := f.meter.Statements()
	if len(before) != pgplan.FixtureRetired+9 || len(beforeStatements) != 1 || len(beforeStatements[0].Measured) != 2 {
		t.Fatalf("baseline enumerated %d claims in %d statements; want %d in one measured statement",
			len(before), len(beforeStatements), pgplan.FixtureRetired+9)
	}
	f.meter.Reset()
	afterClaims, err := f.st.ShownClaims(ctx, "legion", "legion")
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
