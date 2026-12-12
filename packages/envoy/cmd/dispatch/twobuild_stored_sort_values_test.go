//go:build twobuild

// The stored sort values half of the two-build suite: the copies on issue_resolved of each issue's
// rank, created_at, project_key, status and newest event id, which this tree's
// migrations add with the deferred triggers on issues that run issues_issue_resolved_values and
// those on issue_last_event that run issue_last_event_issue_resolved, while the previous build,
// which holds no code that knows them, writes their sources beside this build
// (twobuild_harness_test.go holds the harness every half starts its builds with).

package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The previous build serves on this tree's schema, so each of its writes of an issue fires
// issues_issue_resolved_values, and each event it appends fires the statement trigger on events
// and, through the row of issue_last_event that trigger writes, issue_last_event_issue_resolved, in
// that build's own transactions, although that build reads and writes no copy. Through the
// previous build's routes the test makes a chain of issues and a root, sets a priority on the
// chain's root, moves the root into the chain and out of it, moves the chain's child with its
// subtree under that root, changes a status, comments, moves an issue on the board, and clears the
// priority; beside them the test changes a status with no event and deletes an issue's newest
// event, as operator and seed SQL do. After each write every issue's copies equal their sources
// (requireStoredSortValuesEqualTheirSources), each null where its source is, and issue_resolved
// equals the walk (requireIssueResolvedEqualTheWalk), so the priority the priority orders sort by
// is the recompute's.
//
// Its control is this tree's migrations with 20261210120001 creating no trigger: the previous
// build's status change leaves the copy of that status behind, and
// requireStoredSortValuesEqualTheirSources, which compares the copies with issues and
// issue_last_event, names the issue.
func TestTwoBuildsKeepTheStoredSortValuesEqualToTheirSources(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	builds.startCurrent(t, nil)
	testwait.Until(t, "this build's fills of issue_resolved and of its copies to record themselves done", func() (bool, bool) {
		done := issueResolvedFillDone(t, builds) && issueResolvedValuesFillDone(t, builds)
		return done, done
	})

	project := uniqueProjectKey(t, "SORT")
	previous.createProject(t, project, "Two builds' stored sort values")
	write := func(w sourceWrite) []byte {
		t.Helper()
		answer, err := w.send(previous)
		if err != nil {
			t.Fatalf("through the %s: %v", builds.previousName(), err)
		}
		return answer
	}
	issue := func(title, parent string) string {
		t.Helper()
		return issueKeyOf(t, write(newIssue(project, title, parent)))
	}
	exec := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := builds.database.Pool.Exec(context.Background(), statement, arguments...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	check := func(after string) {
		t.Helper()
		requireStoredSortValuesEqualTheirSources(t, builds, after)
		requireIssueResolvedEqualTheWalk(t, builds, after)
	}

	a := issue("The chain's root", "")
	b := issue("The root's child", a)
	c := issue("The root's grandchild", b)
	d := issue("Another root", "")
	check("the previous build's creates")
	write(patchIssue(a, map[string]any{"priority": 1}))
	check("the previous build sets " + a + "'s priority, which its subtree inherits")
	write(moveUnder(d, b))
	check("the previous build moves " + d + " under " + b)
	write(moveUnder(d, ""))
	check("the previous build unlinks " + d)
	write(moveUnder(b, d))
	check("the previous build moves " + b + " and its subtree under " + d)
	write(patchIssue(c, map[string]any{"status": "in_progress"}))
	check("the previous build changes " + c + "'s status")
	exec(`update issues set status = 'testing' where key = $1`, c)
	check("a status change of " + c + " with no event")
	write(sourceWrite{what: "comment on " + a, method: http.MethodPost, path: "/api/v1/issues/" + a + "/comments",
		body: map[string]any{"body": "A comment the previous build appends"}, status: http.StatusCreated})
	check("the previous build's comment on " + a)
	exec(`delete from events where id = (select max(id) from events where issue_key = $1)`, a)
	check("a delete of " + a + "'s newest event, whose copy moves back to the event before it")
	write(patchIssue(c, map[string]any{"rank": map[string]any{"after": a}}))
	check("the previous build moves " + c + " after " + a + " on the board")
	write(patchIssue(a, map[string]any{"priority": nil}))
	check("the previous build clears " + a + "'s priority, so its subtree resolves none")
}

// requireStoredSortValuesEqualTheirSources fails the test unless every issue's row of
// issue_resolved holds its rank, created_at, project_key and status and its row of
// issue_last_event's last_event_id, null where it has none.
func requireStoredSortValuesEqualTheirSources(t *testing.T, builds *twoBuilds, after string) {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `
		select i.key
		from issues i
		left join issue_resolved r on r.issue_key = i.key
		left join issue_last_event l on l.key = i.key
		where r.issue_key is null
		   or (r.rank, r.created_at, r.project_key, r.status, r.last_event_id)
		      is distinct from (i.rank, i.created_at, i.project_key, i.status, l.last_event_id)
		order by i.key`)
	if err != nil {
		t.Fatalf("after %s, compare the copies with their sources: %v", after, err)
	}
	differ, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("after %s, read the issues whose copies differ: %v", after, err)
	}
	if len(differ) > 0 {
		t.Errorf("after %s, the copies of %v differ from their sources", after, differ)
	}
}

// issueResolvedValuesFillDone is whether the record of the fill of issue_resolved's copies reads
// done (store.IssueResolvedValuesFillDone).
func issueResolvedValuesFillDone(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	done, err := builds.database.IssueResolvedValuesFillDone(context.Background())
	if err != nil {
		t.Fatalf("read the fill of issue_resolved's copies: %v", err)
	}
	return done
}
