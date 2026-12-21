// issue_list_as_of_bounded_test.go holds the issue listing at a cut (listIssuesPageQueryAtCut) to
// what main's grouped progress join answered, over a world whose children move and close between
// the cuts (ao-same), and holds the shared blocks it reads to its page, not to the database, and
// its plan to R4's index rule (ao-bounded, requireListingScans). The one difference between main's
// paged listing at a cut and this change's is the join that counts each page row's children:
// main's grouped read scans every issue in the database to test each reconstructed parent_key
// against the page; this change's lateral reads each page row's children from their candidates
// (issueProgressLateralAtCut). Every other listing text at a cut keeps main's grouped read
// (listingProgressJoin); issue_list_as_of_plan_test.go holds every text at a cut to main's reads,
// the generic plan to its bound, and the route to the custom plan.
package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainListingProgressGrouped is main's grouped progress join for the listing, held letter for
// letter as an oracle: a copy, not the package's own issueProgressGroupedJoin, so main's side does
// not move with the package's text. Splicing it into the head's at-cut listing in place of its
// lateral (issueProgressLateralAtCut) rebuilds main's at-cut listing, which differs from this
// change's in the children count alone.
const mainListingProgressGrouped = `left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key`

// mainAtCutText is main's text of a listing text at a cut: text with its children lateral, where
// it has one, replaced by main's grouped read. A text that has none is main's already.
func mainAtCutText(text string) string {
	return strings.Replace(text, issueProgressLateralAtCut, mainListingProgressGrouped, 1)
}

// mainAtCutListing is main's at-cut paged listing (mainAtCutText).
func mainAtCutListing() string {
	return mainAtCutText(listIssuesPageQueryAtCut)
}

// listingAtCutPageArgs are the arguments a page of one project's issues at a cut takes, the 17 the
// listing's filters bind ($1 to $17, every filter empty but the project, every status, every
// priority) and the page's limit and offset after them (listIssues). No pinned login: a pinned
// listing at a cut is refused before it reads.
func listingAtCutPageArgs(project string, limit, offset int) []any {
	return []any{
		project, []string{}, "", nil, []string{}, false, []int16{}, false,
		nil, nil, []string{}, false, false, false, false, "", "",
		limit, offset,
	}
}

// atCutListingRows runs a listing statement bound to a cut with args on the pool under a context
// that carries no cut, so the pool sends it as given, and answers each row as text, every column
// of it (rowTexts): how two statements' answers are compared here.
func atCutListingRows(t *testing.T, database *store.Store, statement string, args []any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read the listing at the cut: %v", err)
	}
	defer rows.Close()
	var answer [][]any
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of the listing at the cut: %v", err)
		}
		answer = append(answer, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of the listing at the cut: %v", err)
	}
	return rowTexts(answer)
}

// listingNoiseTables are the tables of an issue that a cutBulk writes and the reads at a cut read
// (boundedTables), which the noise of the listing's tests grows.
var listingNoiseTables = boundedTables

// vacuumCutTables vacuums and analyzes the tables a cutBulk writes (listingNoiseTables), so the
// planner sees the new rows and the readings run over a settled table (as settleTables does for
// the issue-read bounded test).
func vacuumCutTables(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) `+strings.Join(listingNoiseTables, ", ")); err != nil {
		t.Fatalf("vacuum and analyze the tables the bulk writes: %v", err)
	}
}

// TestTheListingAtACutAnswersWhatMainsGroupedJoinAnswered is the check ao-same for the listing. It
// lists a project at three cuts with this change's at-cut listing and with main's, each bound to
// the cut and run with no cut on the context, over a world whose children are added, moved and
// closed across the cuts (writeCutWorld). Every column of every row of each pair is equal,
// including each row's children_done and children_total: this change counts a page row's children
// from the candidates its events name, an index's superset of the answer, and the issues shadow's
// own parent_key at the cut decides it, so a child moved away from a page row before the cut is a
// candidate that must not count, as main's grouped read, which reconstructs every issue to test its
// parent, does not count it.
func TestTheListingAtACutAnswersWhatMainsGroupedJoinAnswered(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	// writeCutWorld writes its issues in project AOSM (and another tree in AOSX), with a subject
	// whose children are added after the first cut, moved to another parent after the first and the
	// second, and closed after the first.
	world := writeCutWorld(t, handler, database, settle)
	const project = "AOSM"
	oracle := mainAtCutListing()
	args := listingAtCutPageArgs(project, 50, 0)
	for index, cut := range world.cuts {
		head := atCutListingRows(t, database, boundAtCut(t, listIssuesPageQueryAtCut, cut), args)
		main := atCutListingRows(t, database, boundAtCut(t, oracle, cut), args)
		requireSameAnswers(t, fmt.Sprintf("the listing of %s at cut %d", project, index+1), head, main)
		if len(head) == 0 {
			t.Errorf("the listing of %s at cut %d answered no rows: the fixture did not reach the comparison", project, index+1)
		}
	}
}

// TestTheListingAtACutReadsBlocksInProportionToItsPage is the check ao-bounded for the listing. It
// reads a page of one project's issues at a cut, each page row with its count of children, bound to
// the cut and run with no cut on the context, as the shared blocks of the top node of the
// statement's plan under EXPLAIN (ANALYZE, BUFFERS), a custom plan, run once to warm and then read.
// The project's page and its page rows' children stay fixed; only unrelated issues — other projects
// and other trees, none a page row or a page row's child — are added, ten times as many as the
// database held. This change's listing reads each page row's children from their candidates, so its
// blocks must not grow with the database; main's grouped read scans every issue in the database to
// test its parent against the page, so its blocks must grow (the control). The two answer the same
// rows across the noise.
//
// Its plan, before and after the noise, runs no scan with no index condition more than once, and
// after the noise reads the tables the noise grows with no index condition in its filtered term
// alone (requireListingScans). The controls: the page that reads each candidate with no index
// condition (unkeyedCandidatesListing), which answers the same rows, must fail the first, and the
// grouped oracle after the noise must fail the second.
func TestTheListingAtACutReadsBlocksInProportionToItsPage(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project = "AOLB"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A listing at a cut, bounded"}, "alice")
	parentA := createAtCutIssue(t, handler, project, "A parent", nil)
	parentB := createAtCutIssue(t, handler, project, "Another parent", nil)
	createAtCutIssue(t, handler, project, "A child of the first parent", map[string]any{"parent": parentA})
	createAtCutIssue(t, handler, project, "A child of the second parent", map[string]any{"parent": parentB})
	moved := createAtCutIssue(t, handler, project, "A child moved to the second parent before the cut", map[string]any{"parent": parentA})
	closed := createAtCutIssue(t, handler, project, "A closed child of the first parent", map[string]any{"parent": parentA})
	// The patches move one child away and close another before the cut, so the page's children
	// counts exercise a moved-away child and a done one, and leave an issue.updated the bulk copies.
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"parent": parentB}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice")
	cut := cutAfterSettling(t, database, settle)

	head := boundAtCut(t, listIssuesPageQueryAtCut, cut)
	oracle := boundAtCut(t, mainAtCutListing(), cut)
	args := listingAtCutPageArgs(project, 50, 0)

	template := readCutBulkTemplate(t, database)
	before := func(hours int) string { return fmt.Sprintf(`%s - interval '%d hours'`, cut.Literal(), hours) }
	for _, key := range []string{"AOLN", "AOLM"} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "Unrelated " + key}, "alice")
	}
	seed := func(proj string, first, count int) {
		last := first + count - 1
		cutBulk{project: proj, first: first, count: count, title: `'An unrelated issue ' || n`, states: []cutBulkState{
			{at: before(3), parent: groupParent(proj, first), blocked: nextBlocker(proj, first, last)},
		}}.write(t, database, template)
	}

	seed("AOLN", 1, boundedSeedIssues)
	vacuumCutTables(t, database)
	issues := countRows(t, database, `select count(*) from issues`)
	headBefore, headPlanBefore := sharedBlocks(t, database, head, args...)
	oracleBefore, _ := sharedBlocks(t, database, oracle, args...)
	t.Logf("before the noise: %d issues; the listing read %.0f shared blocks, the grouped oracle %.0f", issues, headBefore, oracleBefore)

	// Ten times as many unrelated issues as the database held, split across the seed's project and a
	// second one, each in trees of ten and blocked by another of its bulk, none of them a page row
	// or under one. The count is read, not boundedSeedIssues, so it covers the page's own rows too.
	each := 5*int(issues) + 1
	seed("AOLN", int(boundedSeedIssues)+1, each)
	seed("AOLM", 1, each)
	vacuumCutTables(t, database)
	issuesAfter := countRows(t, database, `select count(*) from issues`)
	if issuesAfter-issues < 10*issues {
		t.Fatalf("the noise added %d issues, fewer than ten times the %d before it", issuesAfter-issues, issues)
	}
	headAfter, headPlanAfter := sharedBlocks(t, database, head, args...)
	oracleAfter, oraclePlanAfter := sharedBlocks(t, database, oracle, args...)
	t.Logf("after the noise: %d issues; the listing read %.0f shared blocks, the grouped oracle %.0f", issuesAfter, headAfter, oracleAfter)

	requireSameAnswers(t, "the listing of "+project+" at the cut after the noise",
		atCutListingRows(t, database, head, args), atCutListingRows(t, database, oracle, args))

	requireListingScans(t, "the listing at the cut before the noise", headPlanBefore, false)
	requireListingScans(t, "the listing at the cut after the noise", headPlanAfter, true)
	unkeyed := boundAtCut(t, unkeyedCandidatesListing(t), cut)
	requireSameAnswers(t, "the listing that reads each candidate with no index condition, after the noise",
		atCutListingRows(t, database, unkeyed, args), atCutListingRows(t, database, oracle, args))
	_, unkeyedPlan := sharedBlocks(t, database, unkeyed, args...)
	explaintest.RequireControlFails(t, "the listing that reads each candidate with no index condition", "a control",
		"a listing that reads each candidate through an index from one that reads the issues table whole for each", unkeyedPlan,
		func(tb testing.TB) {
			requireListingScans(tb, "the listing that reads each candidate with no index condition", unkeyedPlan, false)
		})
	explaintest.RequireControlFails(t, "the grouped oracle at the cut after the noise", "a control",
		"a listing that reads the tables the noise grows through an index but in its filtered term from one that reads the issues table whole for its page",
		oraclePlanAfter, func(tb testing.TB) {
			requireListingScans(tb, "the grouped oracle at the cut after the noise", oraclePlanAfter, true)
		})

	// The listing's reads grow with its page, not the database, so after ten times as many unrelated
	// issues they stay within twice the reading before the noise and a slack for the indexes it
	// reads going one level deeper; the grouped read, which scans every issue, grows past it.
	bound := func(before float64) float64 { return before*2 + 1500 }
	hold := func(tb testing.TB, name string, blocksBefore, blocksAfter float64) {
		tb.Helper()
		if limit := bound(blocksBefore); blocksAfter > limit {
			tb.Errorf("%s read %.0f shared blocks after the noise, want at most %.0f (%.0f before it): it grows with the database, not with the page",
				name, blocksAfter, limit, blocksBefore)
		}
	}
	hold(t, "the listing at the cut", headBefore, headAfter)
	explaintest.RequireControlFails(t, "the grouped oracle at the cut", "a control",
		"a listing whose blocks grow with its page, from one that scans every issue in the database",
		fmt.Appendf(nil, "the grouped oracle read %.0f shared blocks before the noise and %.0f after", oracleBefore, oracleAfter),
		func(tb testing.TB) { hold(tb, "the grouped oracle at the cut", oracleBefore, oracleAfter) })
}
