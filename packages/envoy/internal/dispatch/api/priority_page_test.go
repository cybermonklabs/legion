package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPriorityPageScopesMembershipBeforePaging(t *testing.T) {
	t.Parallel()
	handler, db, _ := newTestServer(t, testServerOptions{})
	private := createInteractionIssue(t, handler, "VAULT", "Private priority issue", "")
	public := createInteractionIssue(t, handler, "OPEN", "Public priority issue", "")
	seedExec(t, db, "restrict VAULT", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	const priority = "sight-test"
	at := time.Now()
	copySeededRows(t, db, "priority_nodes", seededNodeColumns, [][]any{seededPriorityNode(t, priority, "Sight", "", "alice", "U", at)})
	copySeededRows(t, db, "priority_tuples", seededTupleColumns, [][]any{seededAdvancesTuple(private.Key, priority, at), seededAdvancesTuple(public.Key, priority, at)})
	fillPriorityMembers(t, db)
	trace := &speedTrace{}
	handler, _, _, _ = newRegisteredTestServer(t, testServerOptions{store: db, identity: headerIdentity(db), tracer: trace})
	path := "/api/v1/issues?advances=" + priority + "&limit=1"
	owner := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	request := httptest.NewRequestWithContext(context.WithValue(t.Context(), countedRead{}, true), http.MethodGet, path, nil)
	request.Header.Set("X-Dispatch-User", "bob")
	other := httptest.NewRecorder()
	handler.ServeHTTP(other, request)
	if owner.Code != http.StatusOK || other.Code != http.StatusOK {
		t.Fatalf("owner=%d %s; nonmember=%d %s", owner.Code, owner.Body.String(), other.Code, other.Body.String())
	}
	alice, bob := decodeBody[displaymodel.IssueSummaryPage](t, owner), decodeBody[displaymodel.IssueSummaryPage](t, other)
	if alice.Total != 2 || bob.Total != 1 || len(bob.Issues) != 1 || bob.Issues[0].Key != public.Key || bob.NextAfter != "" {
		t.Fatalf("priority page: owner=%d; nonmember=%s", alice.Total, other.Body.String())
	}
	statements, _ := trace.take()
	if !slices.ContainsFunc(statements, func(statement speedStatement) bool {
		return statement.sql == scopedPriorityPageTexts.stored.atOffset || statement.sql == scopedPriorityPageTexts.resolved.atOffset
	}) {
		t.Error("the nonmember's request did not exercise the scoped indexed priority page")
	}
}

// The page of one priority's issues that the priorities page sends for its first rows, and the
// limit of it: `advances=<id>&open=true&limit=200&offset=0`.
const (
	priorityPageRows  = 200
	priorityPageIndex = "priority_members_order"
)

// TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex holds a page of one priority's issues to
// two requirements, each held apart from the other: it reads only its own rows, and it counts its
// priority from the index. On the corpus of production's counts (seedListCorpus), after a vacuum
// of priority_members, the largest priority's open issues are read 200 at a time, the first page
// at offset 0 and the page after it from the first page's next_after, each on a server whose one
// connection runs every statement under the plan made for its arguments and then under the
// generic plan (newForcedPlan). The statement the server sent must be the page's own
// (priorityPageQuery), and its plan, read under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE) on that
// connection, is held in its two parts:
//
//   - the rows (`CTE priority_page`): an Index Scan of priority_members_order read forward, at most
//     the page's 200 rows and the one past it that says more follow read of the index in all, the
//     rows a filter threw away counted, and no Sort node;
//   - the count (`CTE priority_page_count`): an Index Only Scan of priority_members_order, which
//     fetched no row of the table's heap, and no other read of priority_members.
//
// It prints one line for each, `page rows: …` and `page count: …`, with the reads, the plan's nodes
// and their actual times, which the check c-page-rows greps. A failure names what the plan did: the
// Sort node and its keys, the rows read and by which node, the scan the count made and its heap
// fetches.
//
// Negative controls: the rows ordered by an expression the index cannot serve (rank before the
// status's place, priorityPageOrder) sort the priority's 1,286 open rows, and the test fails naming
// the Sort node, its keys and the rows read; the count reading a column the index does not carry
// (count(m.last_seq) in priority_page_count) reads the table's heap, and the test fails naming the
// scan the count made in place of the Index Only Scan, or its heap fetches.
func TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	corpus := seedListCorpus(t)
	if _, err := corpus.database.Pool.Exec(ctx, `vacuum (analyze) priority_members`); err != nil {
		t.Fatalf("vacuum and analyze priority_members: %v", err)
	}
	t.Log(corpus.String())
	largest := corpus.priorities[0]
	first := fmt.Sprintf("/api/v1/issues?advances=%s&open=true&limit=%d&offset=0", largest, priorityPageRows)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: corpus.database, identity: headerIdentity(corpus.database)})
	opening := readPriorityPageAnswer(t, handler, first)
	if len(opening.Issues) != priorityPageRows || opening.Total != listCorpusLargestOpen || opening.NextAfter == "" {
		t.Fatalf("%s answers %d issues of %d with next_after %q, want %d of the corpus's %d and a next_after", first,
			len(opening.Issues), opening.Total, opening.NextAfter, priorityPageRows, listCorpusLargestOpen)
	}
	after := fmt.Sprintf("/api/v1/issues?advances=%s&open=true&limit=%d&after=%s", largest, priorityPageRows, url.QueryEscape(opening.NextAfter))
	for _, plan := range []struct{ name, mode string }{
		{"the plan made for its arguments", "force_custom_plan"},
		{"the generic plan", "force_generic_plan"},
	} {
		for _, page := range []struct{ name, target string }{
			{"the first page", first},
			{"the page after the first page's last row", after},
		} {
			t.Run(plan.mode+"/"+strings.ReplaceAll(page.name, " ", "_"), func(t *testing.T) {
				forced := newForcedPlan(t, corpus.database, plan.mode)
				began := time.Now()
				_, statement := listingRequest(t, forced.handler, forced.trace, page.target)
				if !isPriorityPageText(statement.sql) {
					t.Fatalf("%s sent a statement that is not a page of one priority's issues (priorityPageQuery)", page.target)
				}
				reading := forced.explain(t, statement, forced.warm(t, page.target, began, planStableWarmBudget))
				where := fmt.Sprintf("%s's open issues, %d a page, %s, %s", largest, priorityPageRows, page.name, plan.name)
				requirePriorityPageRowsFromTheIndex(t, reading, where, priorityPageRows+1)
				requirePriorityPageCountFromTheIndex(t, reading, where)
			})
		}
	}
}

// requirePriorityPageRowsFromTheIndex holds the rows of a page of one priority's issues, the plan's
// `CTE priority_page`, to an Index Scan of priority_members_order in the index's order, at most
// maxRows rows of priority_members read in all, and no sort, and prints their line.
func requirePriorityPageRowsFromTheIndex(t *testing.T, reading forcedPlanReading, where string, maxRows int) {
	t.Helper()
	rows := readingSubplan(t, reading, "CTE priority_page")
	var (
		ordered            *analyzedNode
		read               float64
		reads, scans, sort []string
	)
	for _, node := range rows.everyNode() {
		switch {
		case node.NodeType == "Sort" || node.NodeType == "Incremental Sort":
			sort = append(sort, fmt.Sprintf("%s by %s over %.0f rows", node.NodeType, strings.Join(node.SortKey, ", "), node.Rows*node.Loops))
		case node.RelationName == "priority_members" || strings.HasPrefix(node.IndexName, "priority_members"):
			taken := (node.Rows + node.RemovedByFilter) * node.Loops
			read += taken
			reads = append(reads, fmt.Sprintf("%s: %.0f rows over %.0f loops, %.0f thrown away by its filter", node.name(), node.Rows*node.Loops, node.Loops, node.RemovedByFilter*node.Loops))
			scans = append(scans, node.name())
			if node.NodeType == "Index Scan" && node.IndexName == priorityPageIndex && node.ScanDirection == "Forward" {
				ordered = &node
			}
		}
	}
	if ordered == nil {
		t.Errorf("the page's rows (%s) read no Index Scan using %s forward; they read %v:\n%s", where, priorityPageIndex, reads, reading.plan)
	}
	if read > float64(maxRows) {
		t.Errorf("the page's rows (%s) read %.0f rows of priority_members, want at most %d, including rows skipped by the offset: %v:\n%s",
			where, read, maxRows, reads, reading.plan)
	}
	if len(sort) > 0 {
		t.Errorf("the page's rows (%s) sort: %v, where the index answers in the page's order:\n%s", where, sort, reading.plan)
	}
	t.Logf("page rows: %s, %.0f rows, %d sorts, %.3f ms [%s] (%s)",
		strings.Join(scans, " + "), read, len(sort), rows.TotalTime*rows.Loops, planChain(rows), where)
}

// requirePriorityPageCountFromTheIndex holds the count of a page of one priority's issues, the
// plan's `CTE priority_page_count`, to an Index Only Scan of priority_members_order that fetched no
// row of the heap, and no other read of priority_members, and prints its line.
func requirePriorityPageCountFromTheIndex(t *testing.T, reading forcedPlanReading, where string) {
	t.Helper()
	count := readingSubplan(t, reading, "CTE priority_page_count")
	var (
		onlyIndex *analyzedNode
		reads     []string
	)
	for _, node := range count.everyNode() {
		if node.RelationName != "priority_members" && !strings.HasPrefix(node.IndexName, "priority_members") {
			continue
		}
		reads = append(reads, fmt.Sprintf("%s: %.0f entries, %.0f heap fetches", node.name(), node.Rows*node.Loops, node.HeapFetches))
		if node.NodeType == "Index Only Scan" && node.IndexName == priorityPageIndex {
			onlyIndex = &node
			continue
		}
		t.Errorf("the page's count (%s) reads priority_members through %s, which reads the table, where an Index Only Scan using %s answers it:\n%s",
			where, node.name(), priorityPageIndex, reading.plan)
	}
	if onlyIndex == nil {
		t.Fatalf("the page's count (%s) reads no Index Only Scan using %s; it reads %v:\n%s", where, priorityPageIndex, reads, reading.plan)
	}
	if onlyIndex.HeapFetches != 0 {
		t.Errorf("the page's count (%s) fetched %.0f rows of priority_members' heap through its Index Only Scan, want none after the vacuum:\n%s",
			where, onlyIndex.HeapFetches, reading.plan)
	}
	t.Logf("page count: Index Only Scan using %s, %.0f entries, %.0f heap fetches, %.3f ms [%s] (%s)",
		priorityPageIndex, onlyIndex.Rows*onlyIndex.Loops, onlyIndex.HeapFetches, count.TotalTime*count.Loops, planChain(count), where)
}

// readingSubplan is the node of reading's plan that begins the subplan named name, a term of the
// statement's `with` list ("CTE <term>"), and stops the test where the plan has none.
func readingSubplan(t *testing.T, reading forcedPlanReading, name string) analyzedNode {
	t.Helper()
	for _, node := range reading.top.everyNode() {
		if node.SubplanName == name {
			return node
		}
	}
	t.Fatalf("the plan has no subplan %s:\n%s", name, reading.plan)
	return analyzedNode{}
}

// planChain names the nodes of root's subtree, depth first, each with its actual time on all its
// loops.
func planChain(root analyzedNode) string {
	var named []string
	for _, node := range root.everyNode() {
		named = append(named, fmt.Sprintf("%s %.3f ms", node.name(), node.TotalTime*node.Loops))
	}
	return strings.Join(named, " > ")
}

// priorityPageAnswer is a paged answer of GET /api/v1/issues with its issues as the route wrote
// them, so two answers compare by their bytes.
type priorityPageAnswer struct {
	Issues    json.RawMessage `json:"issues"`
	Total     int             `json:"total"`
	Limit     int             `json:"limit"`
	Offset    int             `json:"offset"`
	NextAfter string          `json:"next_after"`
}

// readPriorityPageAnswer reads one page of target as alice, held to 200 OK, and its issues decoded
// beside it.
func readPriorityPageAnswer(t *testing.T, handler http.Handler, target string) displaymodel.IssueSummaryPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.IssueSummaryPage](t, response)
}

// TestAPriorityPageAnswersAsTheGeneralListing holds the page of one priority's issues to the answer
// of the listing's text of the same request, row for row: on the corpus of production's counts
// (seedListCorpus), for each of its three largest priorities, open issues alone and all of them,
// 50 and 200 at a time, every page by offset, the one past the end included, and every page by
// cursor from the first page's next_after until a page answers none, against a server that sends
// the listing's text for every request (server.priorityPageOff). Each page must carry the same
// issues, in the same order and bytes, and the same total and limit as the general text's page at
// the same place, and next_after exactly where more rows follow it (holdPage); the walk by cursor
// must reach every page. holdPage compares no offset, since a page read by cursor answers offset
// 0 where the general text's page at its place answers that place; the boundary pages below check
// their offsets themselves. The statement each server sent is held to its own: the page's
// (priorityPageQuery) and the listing's paged text.
//
// Then the largest priority's open issues are read at math.MaxInt, the largest offset the listing
// takes, and at the least offset whose sum with the limit passes math.MaxInt. Each page must hold
// no issue and carry the same total and limit as the general text's page, a total above 0, an
// offset equal to the one requested from both servers, and no next_after.
//
// Then a transaction writes the largest priority's members as the board does, a rank moved, a
// member closed into done and another reopened, and commits, and the pages of that priority are
// compared again. Last, three members of the third priority are given a status the lifecycle does
// not hold, as only a direct write of the database leaves one, which sorts after every status of
// it; the pages from four rows before the end, one at a time, are compared, so the walk crosses a
// cursor of a row in the lifecycle and two of rows outside it, whose status's place is
// issueStatusOutsidePlace on the page and null in the listing's text.
//
// The complete listing is compared with that same general statement before and after the writes,
// for the three priorities with and without open, so the shared builder must not truncate it.
//
// Negative control: priorityPageQuery ordering the page by `m.created_at` before the rank, which no
// row of the corpus ties, answers its pages in another order than the listing's, and the test fails
// naming the first page whose bytes part.
func TestAPriorityPageAnswersAsTheGeneralListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	corpus := seedListCorpus(t)
	t.Log(corpus.String())
	pageTrace := &speedTrace{}
	pages, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: corpus.database, tracer: pageTrace, identity: headerIdentity(corpus.database)})
	general, generalTrace := newGeneralListingServer(t, corpus.database)
	both := priorityPageServers{pages: pages, pageTrace: pageTrace, general: general, generalTrace: generalTrace}

	for _, priority := range corpus.priorities[:3] {
		for _, open := range []bool{false, true} {
			both.compareWhole(t, priority, open)
			for _, limit := range []int{50, priorityPageRows} {
				both.compareEveryPage(t, priority, open, limit)
			}
		}
	}

	largest := corpus.priorities[0]
	for _, offset := range []int{math.MaxInt, math.MaxInt - priorityPageRows + 1} {
		target := fmt.Sprintf("/api/v1/issues?advances=%s&open=true&limit=%d&offset=%d", largest, priorityPageRows, offset)
		got, want := both.pageOf(t, target), both.generalOf(t, target)
		holdPage(t, target, got, want, offset)
		var rows []json.RawMessage
		if err := json.Unmarshal(got.Issues, &rows); err != nil {
			t.Fatalf("decode the issues of %s: %v", target, err)
		}
		if len(rows) != 0 || want.Total == 0 || got.Offset != offset || want.Offset != offset {
			t.Fatalf("%s answers %d issues of %d at offset %d, and the listing's text offset %d, want none of a total above 0 at offset %d from both",
				target, len(rows), got.Total, got.Offset, want.Offset, offset)
		}
	}
	t.Logf("%s's open issues at offsets %d and %d answer no issue and their total, as the listing's text", largest, math.MaxInt, math.MaxInt-priorityPageRows+1)

	opening := readPriorityPageAnswer(t, pages, fmt.Sprintf("/api/v1/issues?advances=%s&limit=10", largest))
	if len(opening.Issues) < 3 {
		t.Fatalf("%s's first page holds %d issues, too few to write", largest, len(opening.Issues))
	}
	moved, closed, reopened := opening.Issues[0].Key, opening.Issues[1].Key, ""
	if err := corpus.database.Pool.QueryRow(ctx, `
		select m.issue_key from priority_members m
		where m.priority_id = $1 and m.closed_at is not null
		order by m.issue_key limit 1`, largest).Scan(&reopened); err != nil {
		t.Fatalf("read a closed member of %s: %v", largest, err)
	}
	tx, err := corpus.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writes of %s's members: %v", largest, err)
	}
	for _, write := range []struct {
		what, sql string
		key       string
	}{
		{"move a rank to the end of its status", `update issues set rank = 'zzzzzzzz' where key = $1`, moved},
		{"close a member into done", `update issues set status = 'done', closed_at = now() where key = $1`, closed},
		{"reopen a member with a rank of its own", `update issues set status = 'todo', closed_at = null, rank = '0' where key = $1`, reopened},
	} {
		if _, err := tx.Exec(ctx, write.sql, write.key); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s (%s): %v", write.what, write.key, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writes of %s's members: %v", largest, err)
	}
	t.Logf("after %s's rank moved, %s closed and %s reopened in one transaction", moved, closed, reopened)
	for _, open := range []bool{false, true} {
		both.compareWhole(t, largest, open)
		for _, limit := range []int{50, priorityPageRows} {
			both.compareEveryPage(t, largest, open, limit)
		}
	}

	third := corpus.priorities[2]
	archivePriorityMembers(t, corpus.database, third, false)
	both.compareTheTail(t, third, 4)
	for _, open := range []bool{false, true} {
		both.compareWhole(t, third, open)
	}
}

// priorityPageServers are the two servers a page of one priority's issues is compared on: pages,
// which sends the page's own statement, and general, which sends the listing's text for every
// request, each with the trace that reads what it sent.
type priorityPageServers struct {
	pages, general          http.Handler
	pageTrace, generalTrace *speedTrace
}

// compareWhole holds the complete indexed listing to the independent general statement, with
// the same byte and order comparison the merge-base checks use and no page cut on either side.
func (s priorityPageServers) compareWhole(t *testing.T, priority string, open bool) {
	t.Helper()
	target := fmt.Sprintf("/api/v1/issues?advances=%s&open=%t", priority, open)
	response, sent := listingRequest(t, s.pages, s.pageTrace, target)
	oracle, general := listingRequest(t, s.general, s.generalTrace, target)
	if sent.sql != priorityPageTexts.stored.unpaged && sent.sql != priorityPageTexts.resolved.unpaged {
		t.Fatalf("%s sent a statement that is not the complete indexed listing", target)
	}
	if general.sql != listingTextsV1.stored.unpaged && general.sql != listingTextsV1.resolved.unpaged {
		t.Fatalf("%s sent a statement that is not the complete general listing", target)
	}
	got, want := answerOf(t, response.Body.Bytes(), false), answerOf(t, oracle.Body.Bytes(), false)
	if want.total == 0 {
		t.Fatalf("%s answers no issue, so its complete-listing comparison proves nothing", target)
	}
	holdToAnswer(t, target, "the indexed listing's answer", "the general statement's", got, want)
}

// pageOf reads target of pages, holds the statement it sent to the page's own, and answers it.
func (s priorityPageServers) pageOf(t *testing.T, target string) priorityPageAnswer {
	t.Helper()
	response, sent := listingRequest(t, s.pages, s.pageTrace, target)
	if !isPriorityPageText(sent.sql) {
		t.Fatalf("%s sent a statement that is not a page of one priority's issues (priorityPageQuery)", target)
	}
	return decodeBody[priorityPageAnswer](t, response)
}

// generalOf reads target of general, holds the statement it sent to the listing's paged text, and
// answers it.
func (s priorityPageServers) generalOf(t *testing.T, target string) priorityPageAnswer {
	t.Helper()
	response, sent := listingRequest(t, s.general, s.generalTrace, target)
	if sent.sql != listingTextsV1.stored.paged && sent.sql != listingTextsV1.resolved.paged {
		t.Fatalf("%s sent a statement that is not the listing's paged text, stored or resolved", target)
	}
	return decodeBody[priorityPageAnswer](t, response)
}

// holdPage fails t unless got, a page the page's own statement answered, is want's, the general
// text's page at the same place: the same issues in the same bytes, the same total and limit, and
// a next_after exactly where rows follow the page. It answers got's next_after.
func holdPage(t *testing.T, target string, got, want priorityPageAnswer, offset int) string {
	t.Helper()
	if !bytes.Equal(got.Issues, want.Issues) {
		at := 0
		for at < min(len(got.Issues), len(want.Issues)) && got.Issues[at] == want.Issues[at] {
			at++
		}
		excerpt := func(body []byte) string { return string(body[max(at-80, 0):min(at+160, len(body))]) }
		t.Fatalf("%s answers other issues than the listing's text at offset %d; the bytes part at %d:\n got  %s\n want %s",
			target, offset, at, excerpt(got.Issues), excerpt(want.Issues))
	}
	if got.Total != want.Total || got.Limit != want.Limit {
		t.Fatalf("%s answers total %d and limit %d, and the listing's text at offset %d total %d and limit %d",
			target, got.Total, got.Limit, offset, want.Total, want.Limit)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(got.Issues, &rows); err != nil {
		t.Fatalf("decode the issues of %s: %v", target, err)
	}
	if follow := offset+len(rows) < got.Total; follow != (got.NextAfter != "") {
		t.Fatalf("%s answers %d issues from offset %d of %d with next_after %q, want one exactly where rows follow",
			target, len(rows), offset, got.Total, got.NextAfter)
	}
	return got.NextAfter
}

// compareEveryPage compares every page of priority's issues, open ones alone where open, limit at a
// time: each by offset, the one past the end included, and each by cursor from the first page's
// next_after until a page answers none, with the general text's page at the same offset.
func (s priorityPageServers) compareEveryPage(t *testing.T, priority string, open bool, limit int) {
	t.Helper()
	base := fmt.Sprintf("/api/v1/issues?advances=%s&open=%t&limit=%d", priority, open, limit)
	generalAt := map[int]priorityPageAnswer{}
	var first string
	total := -1
	// Every offset of a page that holds issues, and the first past the end, which holds none.
	for offset := 0; total < 0 || offset < total+limit; offset += limit {
		target := fmt.Sprintf("%s&offset=%d", base, offset)
		want := s.generalOf(t, target)
		generalAt[offset] = want
		next := holdPage(t, target, s.pageOf(t, target), want, offset)
		if offset == 0 {
			first, total = next, want.Total
		}
	}
	if total == 0 {
		t.Fatalf("%s lists no issue, so its comparison proves nothing", base)
	}
	walked := 1
	for after, offset := first, limit; after != ""; offset += limit {
		target := base + "&after=" + url.QueryEscape(after)
		want, read := generalAt[offset]
		if !read {
			t.Fatalf("%s's walk by cursor reaches offset %d, past the %d its total %d holds", base, offset, (total-1)/limit*limit, total)
		}
		after = holdPage(t, target, s.pageOf(t, target), want, offset)
		walked++
	}
	if pages := (total + limit - 1) / limit; walked != pages {
		t.Fatalf("%s's walk by cursor read %d pages of %d issues, want the %d its total %d holds", base, walked, limit, pages, total)
	}
	t.Logf("%s: %d pages of %d issues by offset and by cursor answer as the listing's text", base, walked, total)
}

// compareTheTail compares the last tail issues of priority's issues one at a time: the page at the
// offset tail rows before the end, and each page after it by cursor until a page answers none, with
// the general text's page at the same offset.
func (s priorityPageServers) compareTheTail(t *testing.T, priority string, tail int) {
	t.Helper()
	base := fmt.Sprintf("/api/v1/issues?advances=%s&limit=1", priority)
	total := s.generalOf(t, base+"&offset=0").Total
	offset := total - tail
	target := fmt.Sprintf("%s&offset=%d", base, offset)
	after := holdPage(t, target, s.pageOf(t, target), s.generalOf(t, target), offset)
	var statuses []string
	for offset++; after != ""; offset++ {
		target := base + "&after=" + url.QueryEscape(after)
		got := s.pageOf(t, target)
		after = holdPage(t, target, got, s.generalOf(t, fmt.Sprintf("%s&offset=%d", base, offset)), offset)
		var rows []displaymodel.IssueSummary
		if err := json.Unmarshal(got.Issues, &rows); err != nil || len(rows) != 1 {
			t.Fatalf("decode the one issue of %s: %d issues (%v)", target, len(rows), err)
		}
		statuses = append(statuses, rows[0].Status)
	}
	if offset != total {
		t.Fatalf("%s's walk by cursor from offset %d ended at offset %d, want the total %d", base, total-tail, offset, total)
	}
	if outside := slices.DeleteFunc(slices.Clone(statuses), model.IsIssueStatus); len(outside) < 2 {
		t.Fatalf("%s's last pages stand in %v, want two pages past a row outside the lifecycle at least", base, statuses)
	}
	t.Logf("%s: the last %d issues, standing in %v after the first, answer as the listing's text one at a time by cursor", base, tail, statuses)
}

// TestAPriorityPageRefusesAnAfterItCannotAnswer holds `after` to the pages that take it: a page of
// one priority's issues and nothing else, on a server that sends that page's own statement. Each
// other is 400 INVALID_QUERY, with a message that says which: after beside an offset other than 0,
// after beside a second `advances` id or a key the page does not take (a `q` search), after on a
// listing read at a past time (as_of), a value that is no cursor such a page answered, and a page
// of one priority's issues on a server that still sends the listing's text for it, whose fills
// have not recorded themselves done. cursor is refused as it always was.
func TestAPriorityPageRefusesAnAfterItCannotAnswer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	status := 4
	cursor := priorityPageCursorOf(displaymodel.IssueSummary{Key: "REF-1", Status: model.IssueStatuses[status-1], Rank: "U", CreatedAt: time.Now()})
	undecoded := map[string]string{
		"no base64":        "not a cursor!",
		"no JSON":          base64.RawURLEncoding.EncodeToString([]byte("rank U")),
		"no key":           base64.RawURLEncoding.EncodeToString([]byte(`{"s":4,"r":"U","c":"2026-12-06T00:00:00Z"}`)),
		"no status":        base64.RawURLEncoding.EncodeToString([]byte(`{"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
		"a status past 10": base64.RawURLEncoding.EncodeToString([]byte(`{"s":11,"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
		"a status of 0":    base64.RawURLEncoding.EncodeToString([]byte(`{"s":0,"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
	}
	type refusalCase struct{ name, target, message string }
	refusals := []refusalCase{
		{"after beside offset 3", "/api/v1/issues?advances=ref-p&limit=50&offset=3&after=" + cursor, "after and an offset of 3 name two starts of one page"},
		{"after beside a second advances id", "/api/v1/issues?advances=ref-p&advances=ref-q&limit=50&after=" + cursor, priorityPageAfterRefused},
		{"after beside a q search", "/api/v1/issues?advances=ref-p&q=word&limit=50&after=" + cursor, priorityPageAfterRefused},
		{"after beside advances=any", "/api/v1/issues?advances=any&limit=50&after=" + cursor, priorityPageAfterRefused},
		{"after at a past time", withAsOf(t, "/api/v1/issues?advances=ref-p&limit=50&after="+cursor, databaseCut(t, database)), priorityPageAfterAtCut},
		{"after while the server sends the listing's text", "/api/v1/issues?advances=ref-p&limit=50&after=" + cursor, priorityPageAfterUnserved},
		{"cursor", "/api/v1/issues?advances=ref-p&limit=50&cursor=" + cursor, "cursor is not a query parameter of GET /api/v1/issues"},
	}
	for name, value := range undecoded {
		refusals = append(refusals, refusalCase{"a cursor with " + name,
			"/api/v1/issues?advances=ref-p&limit=50&after=" + url.QueryEscape(value), priorityPageAfterUndecoded})
	}
	refuse := func(on http.Handler, refusal refusalCase) {
		t.Run(strings.ReplaceAll(refusal.name, " ", "_"), func(t *testing.T) {
			response := dispatchRequest(t, on, http.MethodGet, refusal.target, nil, "alice")
			body := decodeBody[refusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || !strings.Contains(body.Error, refusal.message) {
				t.Fatalf("%s: status=%d body=%.400s, want 400 INVALID_QUERY saying %q", refusal.target, response.Code, response.Body.String(), refusal.message)
			}
		})
	}
	for _, refusal := range refusals {
		refuse(handler, refusal)
	}

	// A filled store makes the valid cursor reach the page's own statement (priorityPageQuery), not
	// the unfilled server's refusal (priorityPageAfterUnserved).
	fillPriorityMembers(t, database)
	trace := &speedTrace{}
	paging, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace})
	target := "/api/v1/issues?advances=ref-p&limit=50&after=" + cursor
	if _, sent := listingRequest(t, paging, trace, target); sent.sql != priorityPageTexts.stored.after && sent.sql != priorityPageTexts.resolved.after {
		t.Fatalf("%s on the filled store sent a statement that is not a page of one priority's issues after a cursor (priorityPageQuery)", target)
	}
	unrepresentable := map[string]string{
		"a NUL in its rank": base64.RawURLEncoding.EncodeToString([]byte(`{"s":4,"r":"U\u0000","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
		"a NUL in its key":  base64.RawURLEncoding.EncodeToString([]byte(`{"s":4,"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-\u00001"}`)),
	}
	for name, value := range unrepresentable {
		refuse(paging, refusalCase{"a cursor with " + name,
			"/api/v1/issues?advances=ref-p&limit=50&after=" + url.QueryEscape(value), priorityPageAfterUndecoded})
	}
}
