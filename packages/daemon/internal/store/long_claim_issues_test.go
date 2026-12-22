package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// LongClaimIssues reads the issue keys of the shown claims alone, as recordedNames does: a live
// claim's key, and an over claim's key (claims.over: queued, of an issue that left the workflow for
// good) while its tree is open, lingers, or is an open operator tree. An over claim of a tree whose
// linger ended gives no key, nor does a key shorter than the bound, and each key comes once, in
// byte order. The history fixture's 10,000 over claims of other trees give none either.
func TestLongClaimIssuesReadsTheShownClaimsAlone(t *testing.T) {
	t.Parallel()
	long := func(name string) string { return name + strings.Repeat("LONG", 16) }
	live, openRoot, open, lingering, ended, operator, short := long("LIVE-1"), long("OPEN-2"), long("OPEN-7"), long("LINGER-3"),
		long("ENDED-4"), long("OPERATOR-5"), "LEGION-6"
	seed := `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
 ('` + openRoot + `', '` + openRoot + `', 'LEGION', 'open', 'implementing', 0, 'in_progress', '1', 0, null),
 ('` + open + `', '` + openRoot + `', 'LEGION', 'a child of the open tree, done', 'done', 0, 'done', '7', 0, null),
 ('` + lingering + `', '` + lingering + `', 'LEGION', 'lingering', 'done', 0, 'done', '2', 0, '2026-12-11 00:00:01+00'),
 ('` + ended + `', '` + ended + `', 'LEGION', 'ended', 'done', 0, 'done', '3', 0, '2026-12-10 23:59:59+00'),
 ('` + operator + `', '` + operator + `', 'LEGION', 'operator', 'done', 0, 'done', '5', 0, null);
insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', '` + operator + `', 1, 'operator', false, null);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('token-live', 'legion', '` + live + `', '` + live + `', 'architect', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-live-again', 'legion', '` + live + `', '` + live + `', 'tester', 0, '', '', 'idle', 0, 0, 0, 0),
 ('token-open', 'legion', '` + openRoot + `', '` + open + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-lingering', 'legion', '` + lingering + `', '` + lingering + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-ended', 'legion', '` + ended + `', '` + ended + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-operator', 'legion', '` + operator + `', '` + operator + `', 'tester', 0, '', '', 'queued', 0, 0, 0, 0),
 ('token-short', 'legion', '` + short + `', '` + short + `', 'architect', 0, '', '', 'idle', 0, 0, 0, 0);
analyze claims; analyze issues;`
	f := newPlanFixture(t, pgplan.HistoryFixture, seed)
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	got, err := f.st.LongClaimIssues(context.Background(), "legion", "LEGION", now, 63)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{lingering, live, open, operator}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("LongClaimIssues = %v,\nwant %v: the keys of the live claims and of the over claims of open, lingering and open operator trees, never %s, whose tree's linger ended",
			got, want, ended)
	}
}
