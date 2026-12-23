// issue_list_as_of_plan_test.go holds every listing text at a cut to main's reads, R4: a page at a
// cut counts its rows' children from their candidates, and every other text keeps main's grouped
// read, so no text reads more shared blocks than main's (listingProgressJoin).
package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// writeListingPlanWorld writes project through the handler with two parents, a child of each, a
// child moved from the first parent to the second and a child of the first closed, both before
// the cut; takes the cut; and writes count issues of project and count of other straight into the
// tables (cutBulk), each in trees of ten, each issue's one state before the cut. It answers the
// cut and the template the bulk copied, for a caller that writes more.
func writeListingPlanWorld(t *testing.T, handler http.Handler, database *store.Store, settle func(), project, other string, count int) (asof.Cut, cutBulkTemplate) {
	t.Helper()
	for _, key := range []string{project, other} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "A listing at a cut, planned " + key}, "alice")
	}
	parentA := createAtCutIssue(t, handler, project, "A parent", nil)
	parentB := createAtCutIssue(t, handler, project, "Another parent", nil)
	createAtCutIssue(t, handler, project, "A child of the first parent", map[string]any{"parent": parentA})
	createAtCutIssue(t, handler, project, "A child of the second parent", map[string]any{"parent": parentB})
	moved := createAtCutIssue(t, handler, project, "A child moved to the second parent before the cut", map[string]any{"parent": parentA})
	closed := createAtCutIssue(t, handler, project, "A closed child of the first parent", map[string]any{"parent": parentA})
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"parent": parentB}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice")
	cut := cutAfterSettling(t, database, settle)
	template := readCutBulkTemplate(t, database)
	for _, key := range []string{project, other} {
		writeListingPlanBulk(t, database, template, cut, key, 1001, count)
	}
	vacuumCutTables(t, database)
	return cut, template
}

// writeListingPlanBulk writes count issues of project numbered from first straight into the tables
// (cutBulk), in trees of ten, each blocked by the next, each issue's one state three hours before
// cut.
func writeListingPlanBulk(t *testing.T, database *store.Store, template cutBulkTemplate, cut asof.Cut, project string, first, count int) {
	t.Helper()
	cutBulk{project: project, first: first, count: count, title: `'A bulk issue ' || n`, states: []cutBulkState{{
		at: cut.Literal() + ` - interval '3 hours'`, parent: groupParent(project, first), blocked: nextBlocker(project, first, first+count-1),
	}}}.write(t, database, template)
}

// atMostMains is R4's bound on one listing text at a cut: its shared blocks are at most main's
// text's, with half a percent and ten blocks of room. Over a settled fixture the readings of
// TestNoListingTextAtACutReadsMoreThanMains repeated across six runs, but readings of one plan do
// vary between runs: the page's generic plan read 10,711 or 10,950 shared blocks before the noise
// and 13,937 or 14,011 after it, main's generic plan 179,038 to 194,073 after it, and the page's
// custom plan 485 to 627 before the noise (TestTheListingAtACutReadsBlocksInProportionToItsPage).
// The room keeps a page that a vacuum leaves out of a visibility map from failing a text that
// reads what main's reads, and is far less than the tenth more that an unpaged text reads with
// the lateral (the control).
func atMostMains(tb testing.TB, name string, head, main float64) {
	tb.Helper()
	if limit := main*1.005 + 10; head > limit {
		tb.Errorf("%s read %.0f shared blocks at the cut, want at most %.0f: main's text read %.0f", name, head, limit, main)
	}
}

// TestNoListingTextAtACutReadsMoreThanMains is R4 for every listing text at a cut: the page and the
// unpaged listing, in the default order and the board order (rankListingsV1), of one project and
// of every project. Each text is read with main's text of it (mainAtCutText) over a world of 3,000
// bulk issues in trees of ten beside a child moved away before the cut and a closed one
// (writeListingPlanWorld), each bound to the cut and run with no cut on the context, under a custom
// plan, warmed once and then read (sharedBlocks). Each answers main's rows, and reads at most
// main's shared blocks (atMostMains). Each page reads its rows' children from their candidates,
// and each unpaged text keeps main's grouped read, whose one pass over the issues costs less than
// a probe and a candidate build for each of the up to every issue it lists.
//
// The control is the unpaged listing of every project with the lateral, the join a page at a cut
// counts its rows' children by: it reads about a tenth more than main's, and must fail the bound
// while it answers main's rows.
// If this test fails because it is brittle, delete it.
func TestNoListingTextAtACutReadsMoreThanMains(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, other = "AOLR", "AOLQ"
	cut, _ := writeListingPlanWorld(t, handler, database, settle, project, other, 1500)
	unpaged := func(project string) []any { return listingAtCutPageArgs(project, 0, 0)[:17] }
	texts := []struct {
		name, text string
		paged      bool
		args       []any
	}{
		{"the page of one project", listIssuesPageQueryAtCut, true, listingAtCutPageArgs(project, 50, 0)},
		{"the page of every project", listIssuesPageQueryAtCut, true, listingAtCutPageArgs("", 50, 0)},
		{"the unpaged listing of one project", listIssuesQueryAtCut, false, unpaged(project)},
		{"the unpaged listing of every project", listIssuesQueryAtCut, false, unpaged("")},
		{"the page of one project in the board order", rankListingsV1[rankScopeOneProject].pagedAtCut, true, listingAtCutPageArgs(project, 50, 0)},
		{"the page of every project in the board order", rankListingsV1[rankScopeAll].pagedAtCut, true, listingAtCutPageArgs("", 50, 0)},
		{"the unpaged listing of one project in the board order", rankListingsV1[rankScopeOneProject].atCut, false, unpaged(project)},
		{"the unpaged listing of every project in the board order", rankListingsV1[rankScopeAll].atCut, false, unpaged("")},
	}
	for _, text := range texts {
		head, main := boundAtCut(t, text.text, cut), boundAtCut(t, mainAtCutText(text.text), cut)
		answer := atCutListingRows(t, database, head, text.args)
		requireSameAnswers(t, text.name+" at the cut", answer, atCutListingRows(t, database, main, text.args))
		if len(answer) == 0 {
			t.Errorf("%s answered no rows at the cut: the fixture did not reach the comparison", text.name)
		}
		headBlocks, _ := sharedBlocks(t, database, head, text.args...)
		mainBlocks, _ := sharedBlocks(t, database, main, text.args...)
		t.Logf("%s: %d rows, %.0f shared blocks, main's text %.0f", text.name, len(answer), headBlocks, mainBlocks)
		atMostMains(t, text.name, headBlocks, mainBlocks)
	}

	lateral := strings.Replace(listIssuesQueryAtCut, issueProgressGroupedJoin, issueProgressLateralAtCut, 1)
	if lateral == listIssuesQueryAtCut {
		t.Fatal("the control found no grouped read in the unpaged listing at a cut to put the lateral in")
	}
	control, main := boundAtCut(t, lateral, cut), boundAtCut(t, listIssuesQueryAtCut, cut)
	requireSameAnswers(t, "the control at the cut", atCutListingRows(t, database, control, unpaged("")), atCutListingRows(t, database, main, unpaged("")))
	controlBlocks, _ := sharedBlocks(t, database, control, unpaged("")...)
	mainBlocks, _ := sharedBlocks(t, database, main, unpaged("")...)
	explaintest.RequireControlFails(t, "the unpaged listing of every project with the lateral", "the control",
		"a listing text that reads no more than main's from one that probes each row's candidates",
		fmt.Appendf(nil, "the control read %.0f shared blocks, main's text %.0f", controlBlocks, mainBlocks),
		func(tb testing.TB) {
			atMostMains(tb, "the unpaged listing of every project with the lateral", controlBlocks, mainBlocks)
		})
}
