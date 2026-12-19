// issue_list_as_of_plan_test.go holds every listing text at a cut to main's reads, R4: a page at a
// cut counts its rows' children from their candidates, and every other text keeps main's grouped
// read, so no text reads more shared blocks than main's (listingProgressJoin). It holds the page's
// generic plan to the whole-table scans of the issues heap that main's generic plan makes too, and
// the route to the custom plan it runs every listing at a cut under (queryListing).
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// text's, with half a percent and ten blocks of room. The readings repeat exactly over a settled
// fixture; the room keeps a page that a vacuum leaves out of a visibility map from failing it, and
// is far less than the tenth more that an unpaged text reads with the lateral (the control).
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
// The control is the unpaged listing of every project with the lateral, the text a page at a cut
// sends, which the previous head of this change sent for every listing at a cut: it reads about a
// tenth more than main's, and must fail the bound while it answers main's rows.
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
		if lateral := strings.Contains(text.text, issueProgressLateralAtCut); lateral != text.paged {
			t.Errorf("%s counts its rows' children with the lateral: %t, want %t (listingProgressJoin)", text.name, lateral, text.paged)
		}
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

// genericPlanReading is one reading of a statement's generic plan: the shared blocks of its top
// node; its whole scans of the issues table, each a read of all of one of its relations, a
// sequential scan of its heap or a scan of one of its indexes with no index condition; and the
// loops of its probes of events_issue_state, one for each issue whose state at the cut it builds.
type genericPlanReading struct {
	blocks, stateProbes float64
	wholeScans          []explaintest.Node
	plan                json.RawMessage
}

// scannedRelation is the relation of the issues table a whole scan reads all of: the heap for a
// sequential scan, the index for an index scan.
func scannedRelation(scan explaintest.Node) string {
	if scan.Index != "" {
		return scan.Index
	}
	return scan.Relation
}

// listingGenericPlan is the generic plan of statement, a page of 50 of project's issues at a cut
// bound by hand, run and measured (explaintest.AnalyzedGenericPlan) once to warm and once to read,
// with the listing's arguments written as literals of their types.
func listingGenericPlan(t *testing.T, database *store.Store, name, statement, project string) genericPlanReading {
	t.Helper()
	types := []string{"text", "text[]", "text", "timestamptz", "text[]", "boolean", "smallint[]", "boolean",
		"timestamptz", "timestamptz", "text[]", "boolean", "boolean", "boolean", "boolean", "text", "text", "bigint", "bigint"}
	literals := []string{"'" + project + "'", "'{}'", "''", "null", "'{}'", "false", "'{}'", "false",
		"null", "null", "'{}'", "false", "false", "false", "false", "''", "''", "50", "0"}
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plan: %v", err)
	}
	defer connection.Release()
	explaintest.AnalyzedGenericPlan(t, ctx, connection, name, statement, types, literals)
	plan := explaintest.AnalyzedGenericPlan(t, ctx, connection, name, statement, types, literals)
	nodes := explaintest.Nodes(t, plan)
	reading := genericPlanReading{blocks: nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks, plan: plan}
	for _, node := range nodes {
		switch {
		case node.Relation == "events" && node.Index == "events_issue_state":
			reading.stateProbes += node.Loops
		case node.Relation == "issues" && node.Loops > 0 && node.IndexCond == "" &&
			(node.Type == "Seq Scan" || node.Type == "Index Scan" || node.Type == "Index Only Scan"):
			reading.wholeScans = append(reading.wholeScans, node)
		}
	}
	return reading
}

// issueRelationPages is the size in pages of the issues table's heap and of each of its indexes,
// by name.
func issueRelationPages(t *testing.T, database *store.Store) map[string]float64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname, pg_relation_size(c.oid) / current_setting('block_size')::int
		from pg_class c
		where c.oid = 'issues'::regclass or c.oid in (select x.indexrelid from pg_index x where x.indrelid = 'issues'::regclass)
	`)
	if err != nil {
		t.Fatalf("read the sizes of the issues table's relations: %v", err)
	}
	defer rows.Close()
	pages := map[string]float64{}
	for rows.Next() {
		var name string
		var size int64
		if err := rows.Scan(&name, &size); err != nil {
			t.Fatalf("read the size of one of the issues table's relations: %v", err)
		}
		pages[name] = float64(size)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the sizes of the issues table's relations: %v", err)
	}
	return pages
}

// TestTheListingAtACutKeepsItsGenericPlanToScansOfTheIssuesTable is the plan test of spec v46's
// "How each cut is proven", item 1, for the page at a cut, under the generic plan (plan_cache_mode
// = force_generic_plan), which the route never runs it under (queryListing sets the custom plan,
// TestTheListingAtACutRunsUnderTheCustomPlan) and which a role's or a session's default could
// otherwise choose. A generic plan cannot see whether the request names a project, nor how many
// keys the page's joins carry, so it reads the issues table in whole scans of its heap and of its
// primary key, the same scans main's generic plan makes. Over the world of writeListingPlanWorld,
// then ten times as many unrelated issues:
//   - the page's generic plan builds the state of no unrelated issue: its probes of
//     events_issue_state grow by at most a tenth and 10;
//   - its shared blocks grow by at most the pages its whole scans of the issues table read more,
//     each scan's loops times the pages its relation grew by, and 5% and 100 blocks of room for
//     the rest of what the noise adds (366 blocks, 3.4% of the reading before it, when this test
//     was written);
//   - it reads no more than main's generic plan before and after (atMostMains).
//
// The control is main's generic plan, whose grouped read builds the state of every issue in the
// database to count the page's children: it must fail the same bounds.
func TestTheListingAtACutKeepsItsGenericPlanToScansOfTheIssuesTable(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, other = "AOLG", "AOLH"
	cut, template := writeListingPlanWorld(t, handler, database, settle, project, other, boundedSeedIssues/2)
	head, main := boundAtCut(t, listIssuesPageQueryAtCut, cut), boundAtCut(t, mainAtCutListing(), cut)
	pagesBefore, issues := issueRelationPages(t, database), countRows(t, database, `select count(*) from issues`)
	headBefore := listingGenericPlan(t, database, "listing_at_cut_generic_head", head, project)
	mainBefore := listingGenericPlan(t, database, "listing_at_cut_generic_main", main, project)
	t.Logf("before the noise: %d issues, relations of %v pages; the page's generic plan read %.0f shared blocks and probed the state %.0f times, main's %.0f and %.0f",
		issues, pagesBefore, headBefore.blocks, headBefore.stateProbes, mainBefore.blocks, mainBefore.stateProbes)

	for _, key := range []string{"AOLN", "AOLM"} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "Unrelated " + key}, "alice")
		writeListingPlanBulk(t, database, template, cut, key, 1, 5*int(issues)+1)
	}
	vacuumCutTables(t, database)
	pagesAfter, issuesAfter := issueRelationPages(t, database), countRows(t, database, `select count(*) from issues`)
	if issuesAfter-issues < 10*issues {
		t.Fatalf("the noise added %d issues, fewer than ten times the %d before it", issuesAfter-issues, issues)
	}
	headAfter := listingGenericPlan(t, database, "listing_at_cut_generic_head", head, project)
	mainAfter := listingGenericPlan(t, database, "listing_at_cut_generic_main", main, project)
	t.Logf("after the noise: %d issues, relations of %v pages; the page's generic plan read %.0f shared blocks and probed the state %.0f times, main's %.0f and %.0f",
		issuesAfter, pagesAfter, headAfter.blocks, headAfter.stateProbes, mainAfter.blocks, mainAfter.stateProbes)
	for _, reading := range []struct {
		name    string
		reading genericPlanReading
	}{{"the page's", headAfter}, {"main's", mainAfter}} {
		for _, scan := range reading.reading.wholeScans {
			t.Logf("%s generic plan after the noise: %s, %.0f loops, %.0f shared blocks", reading.name, scan, scan.Loops, scan.SharedHitBlocks+scan.SharedReadBlocks)
		}
	}

	hold := func(tb testing.TB, name string, before, after genericPlanReading) {
		tb.Helper()
		grown := 0.0
		for _, scan := range after.wholeScans {
			grown += scan.Loops * (pagesAfter[scannedRelation(scan)] - pagesBefore[scannedRelation(scan)])
		}
		if limit := before.blocks*1.05 + grown + 100; after.blocks > limit {
			tb.Errorf("%s's generic plan read %.0f shared blocks after the noise, want at most %.0f: %.0f before it, and %.0f pages more in its %d whole scans of the issues table",
				name, after.blocks, limit, before.blocks, grown, len(after.wholeScans))
		}
		if limit := before.stateProbes*1.1 + 10; after.stateProbes > limit {
			tb.Errorf("%s's generic plan probed events_issue_state %.0f times after the noise, want at most %.0f: %.0f before it, so it builds the state of the unrelated issues",
				name, after.stateProbes, limit, before.stateProbes)
		}
	}
	hold(t, "the page at the cut", headBefore, headAfter)
	atMostMains(t, "the page's generic plan before the noise", headBefore.blocks, mainBefore.blocks)
	atMostMains(t, "the page's generic plan after the noise", headAfter.blocks, mainAfter.blocks)
	explaintest.RequireControlFails(t, "main's page at the cut, under the generic plan", "the control",
		"a generic plan that grows with whole scans of the issues table from one that builds the state of every issue",
		fmt.Appendf(nil, "main's generic plan read %.0f shared blocks and probed the state %.0f times before the noise, %.0f and %.0f after",
			mainBefore.blocks, mainBefore.stateProbes, mainAfter.blocks, mainAfter.stateProbes),
		func(tb testing.TB) { hold(tb, "main's page at the cut", mainBefore, mainAfter) })
}

// listingTraceStatement is one statement a traced pool sent for a counted request: its SQL, its
// arguments and the connection that sent it.
type listingTraceStatement struct {
	sql  string
	args []any
	conn *pgx.Conn
}

// listingTrace keeps every statement a traced pool sends for a counted request (countedGet),
// with its arguments: at a cut the store sends a batch one statement at a time in its read-only
// transaction (store's cutBatchResults), so the listing's setting and its statement are each one.
type listingTrace struct {
	mu   sync.Mutex
	sent []listingTraceStatement
}

func (l *listingTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) != nil {
		l.mu.Lock()
		l.sent = append(l.sent, listingTraceStatement{sql: data.SQL, args: slices.Clone(data.Args), conn: conn})
		l.mu.Unlock()
	}
	return ctx
}

func (l *listingTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take returns the statements kept since the last take.
func (l *listingTrace) take() []listingTraceStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := l.sent
	l.sent = nil
	return sent
}

// customPlanFor reports whether sent holds statement right after plan_cache_mode =
// force_custom_plan for the transaction (queueLocalSetting's statement), on the same connection,
// and whether it holds statement at all.
func customPlanFor(sent []listingTraceStatement, statement string) (custom, found bool) {
	index := slices.IndexFunc(sent, func(s listingTraceStatement) bool { return s.sql == statement })
	if index < 0 {
		return false, false
	}
	if index == 0 {
		return false, true
	}
	setting := sent[index-1]
	return setting.sql == localSettingSQL && setting.conn == sent[index].conn &&
		slices.Equal(setting.args, []any{"plan_cache_mode", "force_custom_plan"}), true
}

// TestTheListingAtACutRunsUnderTheCustomPlan reads the listing at a cut through the route,
// GET /api/v1/issues?as_of=, paged and unpaged, in the default order and the board order, and holds
// that each sends its statement, bound to the cut, right after plan_cache_mode =
// force_custom_plan for its read-only transaction, on the same connection (queryListing): the
// statement the server runs is planned for its values, the plan
// TestTheListingAtACutReadsBlocksInProportionToItsPage and TestNoListingTextAtACutReadsMoreThanMains
// bound, never the generic plan, whose whole scans of the issues table
// TestTheListingAtACutKeepsItsGenericPlanToScansOfTheIssuesTable bounds instead. The control is
// the same listing of the present, which sends no setting and keeps the plan Postgres chooses.
func TestTheListingAtACutRunsUnderTheCustomPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	trace := &listingTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: &store.Store{Pool: storetest.Traced(t, database.Pool, trace, nil)},
		// The caller's identity is resolved on the untraced pool, as tracedIssueReadOptions does.
		identity:  headerIdentity(database),
		settle:    time.Hour,
		testHooks: true,
	})
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	const project = "AOLC"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The listing at a cut, through the route"}, "alice")
	parent := createAtCutIssue(t, handler, project, "A parent", nil)
	createAtCutIssue(t, handler, project, "A child", map[string]any{"parent": parent})
	cut := cutAfterSettling(t, database, settle)
	trace.take()

	asOf := "&as_of=" + url.QueryEscape(cut.Time().Format(time.RFC3339Nano))
	for _, read := range []struct{ name, target, statement string }{
		{"the page", "/api/v1/issues?project=" + project + "&limit=50" + asOf, listIssuesPageQueryAtCut},
		{"the unpaged listing", "/api/v1/issues?project=" + project + asOf, listIssuesQueryAtCut},
		{"the page in the board order", "/api/v1/issues?order=rank&project=" + project + "&limit=50" + asOf, rankListingsV1[rankScopeOneProject].pagedAtCut},
		{"the unpaged listing in the board order", "/api/v1/issues?order=rank&project=" + project + asOf, rankListingsV1[rankScopeOneProject].atCut},
	} {
		response := countedGet(t, handler, read.target)
		sent := trace.take()
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", read.target, response.Code, response.Body.String())
		}
		custom, found := customPlanFor(sent, boundAtCut(t, read.statement, cut))
		switch {
		case !found:
			t.Errorf("GET %s sent no statement of %s bound to the cut; it sent %d statements", read.target, read.name, len(sent))
		case !custom:
			t.Errorf("GET %s sent %s at the cut without plan_cache_mode = force_custom_plan right before it in its transaction", read.target, read.name)
		}
	}

	present := "/api/v1/issues?project=" + project + "&limit=50"
	if response := countedGet(t, handler, present); response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", present, response.Code, response.Body.String())
	}
	sent := trace.take()
	if len(sent) == 0 {
		t.Fatalf("GET %s sent no statement the trace kept: the control cannot fail", present)
	}
	for index, statement := range sent {
		if statement.sql == localSettingSQL && slices.Contains(statement.args, any("plan_cache_mode")) {
			t.Errorf("GET %s, the listing of the present, set plan_cache_mode before statement %d of %d: the present keeps the plan Postgres chooses", present, index+1, len(sent))
		}
	}
}
