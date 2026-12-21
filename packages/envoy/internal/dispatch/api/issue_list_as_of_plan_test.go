// issue_list_as_of_plan_test.go holds every listing text at a cut to main's reads, R4: a page at a
// cut counts its rows' children from their candidates, and every other text keeps main's grouped
// read, so no text reads more shared blocks than main's (listingProgressJoin). It holds the page's
// plans to R4's index rule (requireListingScans), its generic plan to the whole scans of the issues
// table it makes before the noise, and the route to the custom plan it runs every listing at a cut
// under (queryListing).
package api

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/testwait"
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
// node; its whole scans of the issues table, each a scan that ran and read all of one of its
// relations, a sequential scan of its heap or a scan of one of its indexes with no index
// condition (listingUnkeyedScans); the loops of its probes of the indexes it builds an issue's
// state at the cut through (listingStateIndexes); the loops of its scans of each index, by the
// index's name; and its index-only scans that fetched heap pages, which make it unsettled
// (settledListingGenericPlan).
type genericPlanReading struct {
	blocks, stateProbes float64
	wholeScans          []explaintest.Node
	indexLoops          map[string]float64
	heapFetches         []explaintest.Node
	plan                json.RawMessage
}

// listingStateIndexes are the indexes a read at a cut builds an issue's state through: the
// issue's, its links', its external links' and its components' in their typed histories (asof's
// shadows), and the issue's from its events for its delivery-rank revision, which has no history.
// A probe is matched on its index alone, since a Bitmap Index Scan names no relation.
var listingStateIndexes = []string{"issues_history_state", "issue_links_history_state",
	"issue_external_links_history_state", "issue_components_history_state", "events_issue_state"}

// scannedRelation is the relation of the issues table a whole scan reads all of: the heap for a
// sequential scan, the index for an index scan.
func scannedRelation(scan explaintest.Node) string {
	if scan.Index != "" {
		return scan.Index
	}
	return scan.Relation
}

// listingFilteredTerm is the subplan of the page's `filtered` term (issueListFilteredAtCut) in a
// plan of the page at a cut: the issues the request's filters match, up to every issue of one
// project or of every project. That is the widest scope a caller gives the page, at which R4 lets
// a plan read a table whole ("How each cut is proven", item 1).
const listingFilteredTerm = "CTE filtered"

// listingUnkeyedScan is one scan of a plan of the page at a cut that read a relation with no index
// condition: the node, the table it read (a Bitmap Index Scan's being its bitmap heap scan's), and
// whether it is in the page's `filtered` term (listingFilteredTerm).
type listingUnkeyedScan struct {
	node     explaintest.Node
	table    string
	filtered bool
}

// String names the scan as a failure and the log cite it: the node, its loops, and its term.
func (s listingUnkeyedScan) String() string {
	term := "beside the filtered term"
	if s.filtered {
		term = "in the filtered term"
	}
	return fmt.Sprintf("%s, %.0f loops, %s", s.node, s.node.Loops, term)
}

// listingUnkeyedScans is every scan of plan, an analyzed plan of the page at a cut, that ran and
// read a relation with no index condition. It is the walk of explaintest.ScansWithoutIndexCond with
// each scan's loops and term, and fails t where the two meet a different number of scans. A scan
// that never ran read nothing for this request: in these plans each such scan is a walk that serves
// a priority or advances filter the request leaves empty.
func listingUnkeyedScans(t testing.TB, plan json.RawMessage) []listingUnkeyedScan {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	var scans []listingUnkeyedScan
	met := 0
	for _, read := range explaintest.ScanReads(t, plan) {
		node := read.Node
		if node.Type != "Seq Scan" && (node.IndexCond != "" || !slices.Contains(searchIndexScanTypes, node.Type)) {
			continue
		}
		met++
		if node.Loops == 0 {
			continue
		}
		scans = append(scans, listingUnkeyedScan{node: node, table: read.Relation, filtered: inListingFilteredTerm(nodes, node)})
	}
	if named := explaintest.ScansWithoutIndexCond(t, plan); len(named) != met {
		t.Fatalf("explaintest.ScansWithoutIndexCond names %d scans with no index condition (%s), and the listing's walk met %d:\n%s",
			len(named), strings.Join(named, "; "), met, explaintest.Outline(t, plan))
	}
	return scans
}

// inListingFilteredTerm reports whether node, one of nodes (explaintest.Nodes), is in the page's
// `filtered` term: it or a node above it begins that term's subplan (listingFilteredTerm).
func inListingFilteredTerm(nodes []explaintest.Node, node explaintest.Node) bool {
	for {
		if node.SubplanName == listingFilteredTerm {
			return true
		}
		if node.Parent < 0 {
			return false
		}
		node = nodes[node.Parent]
	}
}

// requireListingScans holds plan, an analyzed plan of the page at a cut that name names, to R4's
// index rule ("How each cut is proven", item 1), fails tb naming each scan with no index condition
// that breaks it, and logs the ones it allows:
//   - No such scan runs more than once. One that does reads the whole of a table again for each
//     row that drives it, as a read of each page row's candidates with no index condition does
//     (unkeyedCandidatesListing), so its reads grow with the database times the page.
//   - Where grown is set, the only such scans of a table the noise grows (listingNoiseTables) are
//     the `filtered` term's, the widest scope a caller gives the page (listingFilteredTerm). The
//     custom plan holds to that once the noise has made the issues table ten times the size, when
//     the planner prices a whole read of it above the page's keyed reads. Before the noise it may
//     read the issues table whole once for the page's keys too, as it reads asks and artifacts,
//     which the fixture leaves empty, whole at every size; the generic plan, which cannot see the
//     page's size, reads the issues table whole for the page's joins at every size, as main's does.
func requireListingScans(tb testing.TB, name string, plan json.RawMessage, grown bool) {
	tb.Helper()
	var allowed, broken []string
	for _, scan := range listingUnkeyedScans(tb, plan) {
		if scan.node.Loops > 1 || (grown && !scan.filtered && slices.Contains(listingNoiseTables, scan.table)) {
			broken = append(broken, scan.String())
		} else {
			allowed = append(allowed, scan.String())
		}
	}
	if len(broken) > 0 {
		want := "no scan with no index condition that runs more than once"
		if grown {
			want += ", and none of " + strings.Join(listingNoiseTables, ", ") + " but in " + listingFilteredTerm
		}
		tb.Errorf("%s reads %s with no index condition, want %s:\n%s", name, strings.Join(broken, "; "), want, explaintest.Outline(tb, plan))
	}
	tb.Logf("%s reads with no index condition, each once: %s", name, cmp.Or(strings.Join(allowed, "; "), "nothing"))
}

// unkeyedCandidatesListing is the page at a cut with its read of each page row's candidates
// (issueCandidateChildren) unkeyed: it compares c.key with an empty string appended, not c.key
// itself, to candidate.candidate_key, which no index of issues serves, so each candidate's read
// scans the issues table or its primary key whole. It answers the page's rows: the control the
// scan checks (requireListingScans) must fail.
func unkeyedCandidatesListing(t testing.TB) string {
	t.Helper()
	const keyed = "where c.key = candidate.candidate_key"
	unkeyed := strings.Replace(listIssuesPageQueryAtCut, keyed, "where c.key || '' = candidate.candidate_key", 1)
	if unkeyed == listIssuesPageQueryAtCut {
		t.Fatalf("the page at a cut holds no %q to unkey for the control", keyed)
	}
	return unkeyed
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
	reading := genericPlanReading{blocks: nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks, indexLoops: map[string]float64{}, plan: plan}
	for _, node := range nodes {
		if slices.Contains(listingStateIndexes, node.Index) {
			reading.stateProbes += node.Loops
		}
		if node.Index != "" {
			reading.indexLoops[node.Index] += node.Loops
		}
		if node.Type == "Index Only Scan" && node.HeapFetches > 0 {
			reading.heapFetches = append(reading.heapFetches, node)
		}
	}
	for _, scan := range listingUnkeyedScans(t, plan) {
		if scan.table == "issues" {
			reading.wholeScans = append(reading.wholeScans, scan.node)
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

// settledListingGenericPlan is listingGenericPlan's reading of statement once it is settled. A
// reading whose index-only scans fetched heap pages ran before a vacuum had marked those pages
// all-visible, so its blocks hold heap reads that depend on when the vacuum could run, not on the
// plan: it is refused as unsettled, not judged. The wait then lets the servers' work on database
// end (awaitQuietDatabase), vacuums the tables the bulk writes again, with no analyze, so the
// planner keeps the statistics of the first reading, and reads again, until a reading is settled.
// Its failure names the last reading's index-only scans and the heap pages each fetched.
func settledListingGenericPlan(t *testing.T, database *store.Store, name, statement, project string) genericPlanReading {
	t.Helper()
	reading := listingGenericPlan(t, database, name, statement, project)
	testwait.Until(t, name+"'s reading to be settled, with no heap fetch by an index-only scan; refused as unsettled until then (the last reading's fetches)",
		func() (string, bool) {
			if len(reading.heapFetches) > 0 {
				t.Logf("%s's reading refused as unsettled: %s", name, unsettledScans(reading))
				awaitQuietDatabase(t, database, false)
				if _, err := database.Pool.Exec(t.Context(), `vacuum `+strings.Join(listingNoiseTables, ", ")); err != nil {
					t.Fatalf("vacuum the tables the bulk writes: %v", err)
				}
				reading = listingGenericPlan(t, database, name, statement, project)
			}
			return unsettledScans(reading), len(reading.heapFetches) == 0
		})
	return reading
}

// unsettledScans names each index-only scan of reading that fetched heap pages, with its fetches
// and its loops.
func unsettledScans(reading genericPlanReading) string {
	scans := make([]string, 0, len(reading.heapFetches))
	for _, scan := range reading.heapFetches {
		scans = append(scans, fmt.Sprintf("%s fetched %.0f heap pages in %.0f loops", scan, scan.HeapFetches, scan.Loops))
	}
	return strings.Join(scans, "; ")
}

// btreeLevels is the level of each btree index of database's public schema, by name: how many
// levels of pages stand above its leaves, each a block more that a probe of it reads
// (pageinspect's bt_metap). pageinspect is a contrib module of the PostgreSQL image CI runs, and
// CI's role, postgres, may create it in a test's database; a database that refuses it fails the
// test as not run, so a missing extension never reads as a pass.
func btreeLevels(t *testing.T, database *store.Store) map[string]float64 {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `create extension if not exists pageinspect`); err != nil {
		t.Fatalf("NOT RUN: the bound reads each index's btree level with pageinspect's bt_metap, and this database refused the extension: %v", err)
	}
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname, (bt_metap(c.oid::regclass::text)).level
		from pg_class c join pg_am a on a.oid = c.relam
		where c.relkind = 'i' and a.amname = 'btree' and c.relnamespace = 'public'::regnamespace
	`)
	if err != nil {
		t.Fatalf("read the btree levels of the indexes: %v", err)
	}
	defer rows.Close()
	levels := map[string]float64{}
	for rows.Next() {
		var name string
		var level int64
		if err := rows.Scan(&name, &level); err != nil {
			t.Fatalf("read the btree level of an index: %v", err)
		}
		levels[name] = float64(level)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the btree levels of the indexes: %v", err)
	}
	return levels
}

// strayHistoryListing is statement, the page at a cut bound to the cut, with a read beside it of
// the history rows of every issue outside the listed project ($1): whole reads of the four
// histories the page builds an issue's state from (listingStateIndexes), which the noise grows
// tenfold. It answers the page's rows and probes no state index more, so it is the control that
// the bound on blocks, with its credit for the btree levels an index gained, must fail.
func strayHistoryListing(statement string) string {
	stray := make([]string, 0, 4)
	for _, history := range []string{"issues_history", "issue_links_history", "issue_external_links_history", "issue_components_history"} {
		stray = append(stray, `(select count(*) from `+history+` where issue_key not like $1 || '-%')`)
	}
	return `select page.*, stray.rows from (` + statement + `) page, (select ` + strings.Join(stray, " + ") + ` as rows) stray`
}

// TestTheListingAtACutKeepsItsGenericPlanToScansOfTheIssuesTable is the plan test of
// dispatch://INFRA-4847's spec, "How each cut is proven", item 1, for the page at a cut, under the
// generic plan (plan_cache_mode = force_generic_plan), which the route never runs it under
// (queryListing sets the custom plan, TestTheListingAtACutRunsUnderTheCustomPlan) and which a
// role's or a session's default could otherwise choose. A generic plan cannot see whether the
// request names a project, nor how many keys the page's joins carry, so it reads the issues table
// whole in the filtered term and in one or two of the page's joins (the walk up the page's chains,
// subjects_chain, and the read of the components' owners), each scan run once: a sequential scan of
// the heap, or a scan with no index condition of one of its indexes, which index being the
// planner's choice from one run to the next (issues_pkey and issues_project_rank_order both
// appear). It reads two smaller tables whole the same way, each once: asks, and after the noise
// artifacts. Main's generic plan makes those scans too, and one more of the issues table for its
// grouped read. Over the world of writeListingPlanWorld, then ten times as many unrelated issues:
//   - the page's generic plan runs no scan with no index condition more than once, before and
//     after the noise (requireListingScans);
//   - after the noise it reads the issues table whole in no more scans than before it, each run
//     once;
//   - it builds the state of no unrelated issue: its probes of the state indexes
//     (listingStateIndexes) grow by at most a tenth and 10;
//   - its shared blocks grow by at most the pages its whole scans of the issues table read more,
//     each scan's loops times the pages its relation grew by; one block for each loop of a scan of
//     an index for each btree level that index gained (btreeLevels), since a probe that
//     descends one level more reads one block more, and the noise makes the typed histories'
//     state indexes, whose rows are wider than main's state index's, a level deeper; and 5% and
//     100 blocks of room for the rest of what the noise adds (at most 353 blocks, 3.3% of the
//     reading before it, in five runs of this test);
//   - it reads no more than main's generic plan before and after (atMostMains).
//
// Each reading these bounds judge is settled (settledListingGenericPlan): one whose index-only
// scans still fetch heap pages after the vacuum is refused as unsettled, not judged.
//
// The controls: main's generic plan, whose grouped read builds the state of every issue in the
// database to count the page's children, must fail the bounds on blocks and probes; the page that
// also reads the history rows of every unrelated issue (strayHistoryListing), with no probe more,
// must fail the bound on blocks; the page that reads each candidate with no index condition
// (unkeyedCandidatesListing) must fail the scan check; and a reading after the noise with one more
// whole scan of the issues table than the reading before it must fail the bound on whole scans.
func TestTheListingAtACutKeepsItsGenericPlanToScansOfTheIssuesTable(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, other = "AOLG", "AOLH"
	cut, template := writeListingPlanWorld(t, handler, database, settle, project, other, boundedSeedIssues/2)
	head, main := boundAtCut(t, listIssuesPageQueryAtCut, cut), boundAtCut(t, mainAtCutListing(), cut)
	stray := strayHistoryListing(head)
	pagesBefore, issues := issueRelationPages(t, database), countRows(t, database, `select count(*) from issues`)
	levelsBefore := btreeLevels(t, database)
	headBefore := settledListingGenericPlan(t, database, "listing_at_cut_generic_head", head, project)
	mainBefore := settledListingGenericPlan(t, database, "listing_at_cut_generic_main", main, project)
	strayBefore := settledListingGenericPlan(t, database, "listing_at_cut_generic_stray", stray, project)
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
	levelsAfter := btreeLevels(t, database)
	headAfter := settledListingGenericPlan(t, database, "listing_at_cut_generic_head", head, project)
	mainAfter := settledListingGenericPlan(t, database, "listing_at_cut_generic_main", main, project)
	strayAfter := settledListingGenericPlan(t, database, "listing_at_cut_generic_stray", stray, project)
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
	for index, loops := range headAfter.indexLoops {
		if levelsAfter[index] != levelsBefore[index] {
			t.Logf("the page's generic plan after the noise: %s at btree level %.0f, %.0f before it, in %.0f loops", index, levelsAfter[index], levelsBefore[index], loops)
		}
	}

	requireListingScans(t, "the page's generic plan before the noise", headBefore.plan, false)
	requireListingScans(t, "the page's generic plan after the noise", headAfter.plan, false)

	hold := func(tb testing.TB, name string, before, after genericPlanReading) {
		tb.Helper()
		if len(after.wholeScans) > len(before.wholeScans) {
			tb.Errorf("%s's generic plan reads the issues table whole in %d scans after the noise, want at most the %d before it: %v after, %v before",
				name, len(after.wholeScans), len(before.wholeScans), after.wholeScans, before.wholeScans)
		}
		grown := 0.0
		for _, scan := range after.wholeScans {
			if scan.Loops != 1 {
				tb.Errorf("%s's generic plan runs %s %.0f times after the noise, want once: it reads the whole relation again for each row that drives it",
					name, scan, scan.Loops)
			}
			grown += scan.Loops * (pagesAfter[scannedRelation(scan)] - pagesBefore[scannedRelation(scan)])
		}
		deeper := 0.0
		for index, loops := range after.indexLoops {
			deeper += loops * max(levelsAfter[index]-levelsBefore[index], 0)
		}
		if limit := before.blocks*1.05 + grown + deeper + 100; after.blocks > limit {
			tb.Errorf("%s's generic plan read %.0f shared blocks after the noise, want at most %.0f: %.0f before it, %.0f pages more in its %d whole scans of the issues table, and %.0f blocks for the btree levels its indexes gained",
				name, after.blocks, limit, before.blocks, grown, len(after.wholeScans), deeper)
		}
		if limit := before.stateProbes*1.1 + 10; after.stateProbes > limit {
			tb.Errorf("%s's generic plan probed the state indexes %.0f times after the noise, want at most %.0f: %.0f before it, so it builds the state of the unrelated issues",
				name, after.stateProbes, limit, before.stateProbes)
		}
	}
	hold(t, "the page at the cut", headBefore, headAfter)
	atMostMains(t, "the page's generic plan before the noise", headBefore.blocks, mainBefore.blocks)
	atMostMains(t, "the page's generic plan after the noise", headAfter.blocks, mainAfter.blocks)
	explaintest.RequireControlFails(t, "main's page at the cut, under the generic plan", "a control",
		"a generic plan that grows with whole scans of the issues table from one that builds the state of every issue",
		fmt.Appendf(nil, "main's generic plan read %.0f shared blocks and probed the state %.0f times before the noise, %.0f and %.0f after",
			mainBefore.blocks, mainBefore.stateProbes, mainAfter.blocks, mainAfter.stateProbes),
		func(tb testing.TB) { hold(tb, "main's page at the cut", mainBefore, mainAfter) })
	explaintest.RequireControlFails(t, "the page that also reads every unrelated issue's history rows, under the generic plan", "a control",
		"a generic plan whose blocks grow only with the btree levels its indexes gained from one that reads the unrelated issues' history",
		fmt.Appendf(nil, "the stray page's generic plan read %.0f shared blocks and probed the state %.0f times before the noise, %.0f and %.0f after",
			strayBefore.blocks, strayBefore.stateProbes, strayAfter.blocks, strayAfter.stateProbes),
		func(tb testing.TB) {
			hold(tb, "the page that reads the unrelated issues' history", strayBefore, strayAfter)
		})
	extra := headAfter
	extra.wholeScans = append(slices.Clone(headBefore.wholeScans), explaintest.Node{Type: "Seq Scan", Relation: "issues", Loops: 1})
	explaintest.RequireControlFails(t, "the page's reading after the noise with one more whole scan of the issues table", "a control",
		"a generic plan that reads the issues table whole as often as before the noise from one that reads it whole once more",
		headAfter.plan, func(tb testing.TB) { hold(tb, "the page with one more whole scan", headBefore, extra) })
	unkeyedAfter := listingGenericPlan(t, database, "listing_at_cut_generic_unkeyed", boundAtCut(t, unkeyedCandidatesListing(t), cut), project)
	explaintest.RequireControlFails(t, "the page that reads each candidate with no index condition, under the generic plan", "a control",
		"a page that reads each candidate through an index from one that reads the issues table whole for each", unkeyedAfter.plan,
		func(tb testing.TB) {
			requireListingScans(tb, "the page that reads each candidate with no index condition, under the generic plan", unkeyedAfter.plan, false)
		})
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
