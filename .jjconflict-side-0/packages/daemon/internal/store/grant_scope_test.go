package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// The session and tree are deliberately shared by irrelevant issues: removing
// the issue filter must make the query read beyond the three target claims.
func TestAGrantReadsNoClaimOfAnotherIssue(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, pgplan.HistoryFixture, `
update claims set tree = 'LEGION-ROOT', session = 'shared' where project = 'legion';
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('target-architect','legion','LEGION-ROOT','LEGION-1','architect',0,'shared','','idle',0,0,0,0),
 ('target-tester','legion','LEGION-ROOT','LEGION-1','tester',0,'shared','','idle',0,0,0,0),
 ('target-reviewer','legion','LEGION-ROOT','LEGION-1','reviewer',0,'shared','','idle',0,0,0,0);
analyze claims`)
	_, found, err := f.st.GrantClaim(context.Background(), "legion", "LEGION-1", "LEGION-ROOT", "shared")
	if err != nil || !found {
		t.Fatalf("grant claim: found=%t err=%v", found, err)
	}
	statements := f.meter.Statements()
	if len(statements) != 1 || len(statements[0].Measured) != 2 {
		t.Fatalf("captured %d statements, want one measured in both plan forms", len(statements))
	}
	for _, measured := range statements[0].Measured {
		var examined float64
		for _, scan := range pgplan.Scans(t, measured.Plan, "claims") {
			examined += (scan.Rows + scan.RowsRemovedByFilter) * scan.Loops
		}
		if examined > 3 {
			t.Errorf("%s plan examined %.0f claims, want at most the issue's three:\n%s", measured.Form, examined, pgplan.Outline(t, measured.Plan))
		}
	}
}
