package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// A Sandbox of a retired claim from a closed tree resolves its issue key through its Secret,
// not the claim lookup. Duplicate claims for the same live issue must not duplicate its key.
func TestLongClaimIssuesReadsTheShownClaimsAlone(t *testing.T) {
	t.Parallel()
	long := func(name string) string { return name + strings.Repeat("LONG", 16) }
	live, open, ended, operator, short := long("LIVE-1"), long("OPEN-2"), long("ENDED-4"), long("OPERATOR-5"), "LEGION-6"
	seed := `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('` + open + `', '` + open + `', 'LEGION', 'open', 'implementing', 0, 'in_progress', '1', 0),
 ('` + ended + `', '` + ended + `', 'LEGION', 'ended', 'done', 0, 'done', '3', 0);
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', '` + operator + `', 1, 'operator', false, null);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('token-live', 'legion', '` + live + `', '` + live + `', 'architect', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-live-again', 'legion', '` + live + `', '` + live + `', 'tester', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-open', 'legion', '` + open + `', '` + open + `', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-ended', 'legion', '` + ended + `', '` + ended + `', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-operator', 'legion', '` + operator + `', '` + operator + `', 'tester', 0, '', '', 'retired', 0, 0, 0, 0),
 ('token-short', 'legion', '` + short + `', '` + short + `', 'architect', 0, '', '', 'idle', 0, 0, 0, 0);
analyze claims; analyze issues;`
	f := newPlanFixture(t, pgplan.HistoryFixture, seed)
	got, err := f.st.LongClaimIssues(context.Background(), "legion", "LEGION", 63)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{live, open, operator}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("LongClaimIssues = %v, want %v: no key for the retired claim of closed tree %s", got, want, ended)
	}
}
