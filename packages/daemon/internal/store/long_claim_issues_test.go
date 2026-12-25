package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

func TestLongClaimIssuesReadsTheShownClaimsAlone(t *testing.T) {
	t.Parallel()
	long := func(name string) string { return name + strings.Repeat("LONG", 16) }
	live, openRoot, open, left, closed, operator, short := long("LIVE-1"), long("OPEN-2"), long("OPEN-7"), long("LEFT-3"),
		long("CLOSED-4"), long("OPERATOR-5"), "LEGION-6"
	seed := `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('` + openRoot + `', '` + openRoot + `', 'LEGION', 'open', 'implementing', 0, 'in_progress', '1', 0),
 ('` + open + `', '` + openRoot + `', 'LEGION', 'a child of the open tree, done', 'done', 0, 'done', '7', 0),
 ('` + left + `', '` + left + `', 'LEGION', 'left', 'done', 0, 'done', '2', 0),
 ('` + closed + `', '` + closed + `', 'LEGION', 'closed', 'done', 0, 'done', '3', 0),
 ('` + operator + `', '` + operator + `', 'LEGION', 'operator', 'done', 0, 'done', '5', 0);
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', '` + operator + `', 1, 'operator', false, null),
 ('legion', '` + left + `', 1, 'workflow', false, null),
 ('legion', '` + closed + `', 1, 'workflow', true, '2026-12-10 23:59:59+00');
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('token-live', 'legion', '` + live + `', '` + live + `', 'architect', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-live-again', 'legion', '` + live + `', '` + live + `', 'tester', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-open', 'legion', '` + openRoot + `', '` + open + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-left', 'legion', '` + left + `', '` + left + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-closed', 'legion', '` + closed + `', '` + closed + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-operator', 'legion', '` + operator + `', '` + operator + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-short', 'legion', '` + short + `', '` + short + `', 'architect', 0, '', '', 'idle', 0, 0, 0, 0);
analyze claims; analyze issues;`
	f := newPlanFixture(t, pgplan.HistoryFixture, seed)
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	got, err := f.st.LongClaimIssues(context.Background(), "legion", "LEGION", now, 63)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{left, live, open, operator}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("LongClaimIssues = %v,\nwant %v: the keys of the live claims and of the over claims of open trees, of trees whose root left the workflow and are not cleaned up, and of open operator trees, never %s, whose tree's cleanup is confirmed",
			got, want, closed)
	}
}
