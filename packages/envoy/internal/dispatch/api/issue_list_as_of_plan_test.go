package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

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

func writeListingPlanBulk(t *testing.T, database *store.Store, template cutBulkTemplate, cut asof.Cut, project string, first, count int) {
	t.Helper()
	cutBulk{project: project, first: first, count: count, title: `'A bulk issue ' || n`, states: []cutBulkState{{
		at: cut.Literal() + ` - interval '3 hours'`, parent: groupParent(project, first), blocked: nextBlocker(project, first, first+count-1),
	}}}.write(t, database, template)
}

func atMostMains(tb testing.TB, name string, head, main float64) {
	tb.Helper()
	if limit := main*1.005 + 10; head > limit {
		tb.Errorf("%s read %.0f shared blocks at the cut, want at most %.0f: main's text read %.0f", name, head, limit, main)
	}
}

// If this test fails because it is brittle, delete it.
func TestNoListingTextAtACutReadsMoreThanMains(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, other = "AOLR", "AOLQ"
	cut, _ := writeListingPlanWorld(t, handler, database, settle, project, other, 1500)
	unpaged := func(project string) []any { return listingAtCutPageArgs(project, 0, 0)[:issueListFiltersParameters] }
	byRank := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})
	mainUnpaged := mainListingAtCut(issueListProjectFilter, issueListOrder, false)
	texts := []struct {
		name, text, main string
		args             []any
	}{
		{"the page of one project", listingTextsV1.pagedAtCut, mainListingAtCut(issueListProjectFilter, issueListOrder, true), listingAtCutPageArgs(project, 50, 0)},
		{"the page of every project", listingTextsV1.pagedAtCut, mainListingAtCut(issueListProjectFilter, issueListOrder, true), listingAtCutPageArgs("", 50, 0)},
		{"the page of one project in the board order", rankProjectListingsV1.pagedAtCut, mainListingAtCut(`(i.project_key = $1::text)`, byRank, true), listingAtCutPageArgs(project, 50, 0)},
		{"the page of every project in the board order", rankListingsV1.pagedAtCut, mainListingAtCut(`($1::text = '')`, byRank, true), listingAtCutPageArgs("", 50, 0)},
		{"the whole of one project", listingTextsV1.atCut, mainUnpaged, unpaged(project)},
		{"the whole of every project", listingTextsV1.atCut, mainUnpaged, unpaged("")},
	}
	for _, text := range texts {
		head, main, headArgs := boundAtCut(t, text.text, cut), boundAtCut(t, text.main, cut), withListingCut(text.args, cut)
		answer := atCutListingRows(t, database, head, headArgs)
		requireSameAnswers(t, text.name+" at the cut", answer, atCutListingRows(t, database, main, text.args))
		if len(answer) == 0 {
			t.Errorf("%s answered no rows at the cut: the fixture did not reach the comparison", text.name)
		}
		headBlocks, _ := sharedBlocks(t, database, head, headArgs...)
		mainBlocks, _ := sharedBlocks(t, database, main, text.args...)
		t.Logf("%s: %d rows, %.0f shared blocks, main's text %.0f", text.name, len(answer), headBlocks, mainBlocks)
		atMostMains(t, text.name, headBlocks, mainBlocks)
	}

	lateral := strings.Replace(mainUnpaged, mainListingProgressGrouped, issueProgressLateralAtCut, 1)
	if lateral == mainUnpaged {
		t.Fatal("the control found no grouped read in main's unpaged listing at a cut to put the lateral in")
	}
	control, main := boundAtCut(t, lateral, cut), boundAtCut(t, mainUnpaged, cut)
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
