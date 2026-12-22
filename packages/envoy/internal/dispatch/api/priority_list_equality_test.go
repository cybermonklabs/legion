package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestAPriorityListAnswersAsTheMergeBaseAnswers checks that the optimized listing gives the
// same bytes as the merge base's text. Each request runs over a small graph with component
// attachments of every kind (seedListGraph). The listing statement it sends is run again with the
// same arguments twice: in main's text at 8d354c25, the commit this comparison uses
// (mainListing, frozen in testdata letter for letter, so no part of this change is on both
// sides), on a connection that plans each run for its arguments, and in its own text on one
// generic plan. The answer the server wrote, and the generic plan's answer encoded as the server
// encodes it, must each be the bytes of main's answer. Both fills are done, so a request that
// names an `advances` key sends the resolved text, which reads each row's repository, priority
// and component owner from issue_resolved (listingResolved).
//
// The requests are the `advances` filter in every form the route takes (one id, two, none, any, a
// keyword beside an id, the id of a priority that is gone and one no priority carries) and every
// filter the listing comparison covers, unpaged and on two pages, plus a page past the end.
// The fixture counts rule out comparisons that agree only because the filter matched nothing
// or omitted some rows. A separate plan witness reads the production-size corpus.
//
// /api/v2's list writes texts of its own (issue_list_v2.go), over its own filters, which main's
// frozen texts do not cover; its answers are held by the /api/v2 issue-list tests
// (v2_issue_filters_test.go, v2_issue_page_test.go). Last, an issue parentDepthCap+1 links below an
// issue that states the same priority is
// added to the graph (seedOriginPastTheCap), which `own=true` must keep as main's text does, and a
// chain of parentDepthCap+2 issues whose root alone holds a priority, a repository and a component
// attachment (seedValuesPastTheCap), whose issue parentDepthCap links below the root takes all
// three from it and whose issue one link deeper takes none, as main's walk answers.
func TestAPriorityListAnswersAsTheMergeBaseAnswers(t *testing.T) {
	t.Parallel()
	t.Run("listing graph", func(t *testing.T) {
		listAnswersAsTheMergeBaseAnswers(t, listingResolved)
	})
	t.Run("production corpus plan", func(t *testing.T) {
		corpus := seedListCorpus(t)
		t.Log(corpus.String())
		const limit, offset = 50, 100
		target := fmt.Sprintf("/api/v1/issues?advances=%s&limit=%d&offset=%d", corpus.priorities[0], limit, offset)
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			plan := newForcedPlan(t, corpus.database, mode)
			response, sent := listingRequest(t, plan.handler, plan.trace, target)
			if sent.sql != priorityPageTexts.resolved.atOffset {
				t.Fatalf("%s did not send the resolved indexed page under %s", target, mode)
			}
			page := decodeBody[displaymodel.IssueSummaryPage](t, response)
			if len(page.Issues) != limit || page.Total != listCorpusLargest || page.Offset != offset || page.NextAfter == "" {
				t.Fatalf("%s under %s answers %d of %d issues at offset %d with cursor %q, want %d of %d at offset %d and a cursor",
					target, mode, len(page.Issues), page.Total, page.Offset, page.NextAfter, limit, listCorpusLargest, offset)
			}
			requirePriorityPageRowsFromTheIndex(t, plan.explain(t, sent, 1), mode, offset+limit+1)
		}
	})
}

// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill is the same comparison over a
// deployment whose fill of priority_members has recorded itself done and whose fill of
// issue_resolved has not, so a request that names an `advances` key sends the stored text, which
// takes the membership from priority_members and walks each row's chain for its other values: the
// listing must answer the same bytes on either side of the second fill.
func TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill(t *testing.T) {
	t.Parallel()
	listAnswersAsTheMergeBaseAnswers(t, listingStored)
}

// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill is the same comparison over a
// deployment whose fills have not recorded themselves done, so the server sends the walking texts:
// the listing must answer the same bytes on either side of the fills.
func TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill(t *testing.T) {
	t.Parallel()
	listAnswersAsTheMergeBaseAnswers(t, listingWalk)
}

// TestAPriorityListAnswersAsTheMergeBaseAnswersOnAccessTree is the comparison over a second
// corpus, AccessTree (issuelistseed.AccessTree), as a reader who sees every project, which
// /api/v1's listing reads every issue as: its chains pass from one project into the other and back,
// its hidden middle holds a priority of its own that the issues below it inherit, its priority top
// passes one down through an issue of the other project, d4 states access-03 and its restating
// child states access-01, which an issue above it carries. Both fills are recorded done, so each
// request, each naming an `advances` key, sends the resolved text, which takes the membership from
// priority_members and each row's priority from issue_resolved: its answers must be main's walk
// byte for byte. The /api/v2 list reads the same two tables for a reader who sees every project
// (issueChainFilterTermsV2Stored), so this holds them to the walk on AccessTree's shapes beside
// the listing graph's (seedListGraph).
func TestAPriorityListAnswersAsTheMergeBaseAnswersOnAccessTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree); err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	// The route fills each routed row's route_status from the listener's roster, which the merge
	// base's text read alone does not, so AccessTree's routes are cleared: what this test compares
	// is the membership the stored read and the walk answer.
	if _, err := database.Pool.Exec(ctx, `update issues set route = null where route is not null`); err != nil {
		t.Fatalf("clear AccessTree's routes: %v", err)
	}
	recordV2ChainFills(t, database, true)
	if _, err := database.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum and analyze AccessTree: %v", err)
	}
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	if !served.priorityMembersFilled(ctx) || !served.issueResolvedFilled(ctx) {
		t.Fatalf("the server reads the fills of priority_members and issue_resolved done = %t and %t, want both done",
			served.priorityMembersFilled(ctx), served.issueResolvedFilled(ctx))
	}
	mergeBase := &server{deps: Deps{Store: planCacheStore(t, database, "force_custom_plan", 4)}}
	generic := &server{deps: Deps{Store: planCacheStore(t, database, "force_generic_plan", 4)}}
	for _, query := range []string{
		"advances=access-01",
		"advances=access-02",
		"advances=access-03",
		"advances=access-01&advances=access-03",
		"advances=any",
		"advances=none",
		"advances=access-01&own=true",
		"advances=any&own=true",
		"advances=any&priority=1",
		"advances=any&priority=2",
		"advances=any&priority=3",
		"advances=access-01&priority=3&project=PA",
	} {
		for _, paging := range []string{"", "limit=50", "limit=50&offset=50"} {
			target := "/api/v1/issues?" + strings.Trim(query+"&"+paging, "&")
			if want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic, target); want.total == 0 {
				t.Errorf("%s answers no issue in the merge base's text, so its comparison proves nothing", target)
			}
		}
	}
}

// listAnswersAsTheMergeBaseAnswers is the comparison of all three, with the fills' records written
// before the server's first read as a deployment's stand where a request that names an `advances`
// key sends source's texts (server.listingSource): neither fill done for the walking texts,
// priority_members' alone for the stored ones, and both for the resolved ones. It holds the
// statement the server sends to a text only for the requests it checks explicitly: of those that
// name an `advances` key, to source's text, and of those that name none, to the walking text at
// every state of the fills. The comparison loop's requests take whichever of the texts the server
// sends, and are held to the answer of main's text on it (compareWithMergeBase).
func listAnswersAsTheMergeBaseAnswers(t *testing.T, source issueListingSource) {
	t.Helper()
	began := time.Now()
	database := seedListGraph(t)
	t.Logf("cloned the listing graph in %s", time.Since(began))
	began = time.Now()
	ctx := context.Background()
	membersDone, resolvedDone := source != listingWalk, source == listingResolved
	if _, err := database.Pool.Exec(ctx, `update priority_members_fill set done = $1`, membersDone); err != nil {
		t.Fatalf("write the fill of priority_members done = %t: %v", membersDone, err)
	}
	if _, err := database.Pool.Exec(ctx, `update issue_resolved_fill set done = $1`, resolvedDone); err != nil {
		t.Fatalf("write the fill of issue_resolved done = %t: %v", resolvedDone, err)
	}
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	if got := served.priorityMembersFilled(ctx); got != membersDone {
		t.Fatalf("the server reads the fill of priority_members done = %t, want %t", got, membersDone)
	}
	if got := served.issueResolvedFilled(ctx); got != resolvedDone {
		t.Fatalf("the server reads the fill of issue_resolved done = %t, want %t", got, resolvedDone)
	}
	// Single-priority listings share the indexed builder wherever membership is stored
	// (priorityPageSource: the graph's fields and order fills are done), complete or paged.
	priorityList := listingTextsV1.selectText(false, false, source)
	priorityPage := listingTextsV1.selectText(false, true, source)
	if source != listingWalk {
		priorityList = priorityPageTexts.of(source).unpaged
		priorityPage = priorityPageTexts.of(source).atOffset
	}
	for _, check := range []struct {
		target string
		source issueListingSource
		text   string
	}{
		{"/api/v1/issues?advances=" + listGraphLargest, source, priorityList},
		{"/api/v1/issues?advances=" + listGraphLargest + "&limit=50", source, priorityPage},
		// A request that names no `advances` key, `own=true` alone among them, filters nothing by
		// the membership, so it sends the walking text at every state of the fills.
		{"/api/v1/issues?limit=50", listingWalk, listingTextsV1.selectText(false, true, listingWalk)},
		{"/api/v1/issues?own=true&limit=50", listingWalk, listingTextsV1.selectText(false, true, listingWalk)},
	} {
		if _, sent := listingRequest(t, handler, trace, check.target); sent.sql != check.text {
			t.Fatalf("%s sent a statement that is not the text of source %d it must send where a request that names an `advances` key sends source %d's", check.target, check.source, source)
		}
	}
	mergeBase := &server{deps: Deps{Store: planCacheStore(t, database, "force_custom_plan", 1)}}
	generic := &server{deps: Deps{Store: planCacheStore(t, database, "force_generic_plan", 1)}}
	compare := func(t *testing.T, target string) listAnswer {
		t.Helper()
		want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic, target)
		return want
	}

	largest, second, third := listGraphLargest, listGraphSecond, listGraphThird
	t.Run("filters", func(t *testing.T) {
		// Serial requests reuse the server and prepared statements and keep the trace
		// attributable to one request.
		for _, filter := range listGraphFilters {
			name := filter.query
			if name == "" {
				name = "unfiltered"
			}
			t.Run(name, func(t *testing.T) {
				var whole listAnswer
				for _, paging := range []string{"", "limit=1", "limit=1&offset=1"} {
					target := "/api/v1/issues?" + strings.Trim(filter.query+"&"+paging, "&")
					want := compare(t, target)
					if want.total != filter.total {
						t.Errorf("%s answers %d issues, want the graph's %d", target, want.total, filter.total)
					}
					if paging == "" {
						whole = want
						if filter.query == "advances=none&advances=any" {
							holdListGraphBoundaries(t, whole.body)
						}
						if filter.query == listGraphRankFilter && !slices.Equal(whole.keys, []string{"PRD01-5", "PRD01-10"}) {
							t.Errorf("%s orders %v, want PRD01-5 before PRD01-10 by rank", target, whole.keys)
						}
						continue
					}
					first := 0
					if paging == "limit=1&offset=1" {
						first = min(1, len(whole.keys))
					}
					keys := whole.keys[first:min(first+1, len(whole.keys))]
					if !slices.Equal(want.keys, keys) {
						t.Errorf("%s answers %v, want page %v from the complete listing", target, want.keys, keys)
					}
				}
			})
		}
		t.Run("a page past the end", func(t *testing.T) {
			target := fmt.Sprintf("/api/v1/issues?advances=%s&limit=1&offset=%d", largest, listGraphLargestTotal+2)
			if want := compare(t, target); want.total != listGraphLargestTotal || len(want.keys) != 0 {
				t.Errorf("a page past the end answers %d issues of %d, want none of %d", len(want.keys), want.total, listGraphLargestTotal)
			}
		})
	})

	// Direct database writes can leave statuses outside the lifecycle. The complete listing
	// must keep their place after every lifecycle status, on both plans and in every fill phase.
	archivePriorityMembers(t, database, third, true)
	for _, priority := range []string{largest, second, third} {
		for _, open := range []bool{false, true} {
			target := fmt.Sprintf("/api/v1/issues?advances=%s&open=%t", priority, open)
			if want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic, target); want.total == 0 {
				t.Fatalf("%s answers no issue, so its complete-listing comparison proves nothing", target)
			}
		}
	}

	deepest, parent := seedOriginPastTheCap(t, database, third)
	for _, target := range []string{
		"/api/v1/issues?advances=" + third + "&own=true&parent=" + parent,
		"/api/v1/issues?advances=any&own=true&parent=" + parent + "&limit=50",
	} {
		if want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic, target); !slices.Equal(want.keys, []string{deepest}) {
			t.Errorf("%s answers %v in the merge base's text, want %s, which originates %s %d links below its root", target, want.keys, deepest, third, parentDepthCap+1)
		}
	}

	chain := seedValuesPastTheCap(t, database, second)
	for _, paging := range []string{"", "&limit=50"} {
		target := "/api/v1/issues?advances=any&advances=none&project=" + valuesPastTheCapProject + paging
		want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic, target)
		if len(want.keys) != len(chain) {
			t.Fatalf("%s answers %d issues in the merge base's text, want the chain's %d", target, len(want.keys), len(chain))
		}
		var issues []displaymodel.IssueSummary
		if paging == "" {
			if err := json.Unmarshal(want.body, &issues); err != nil {
				t.Fatalf("decode %s: %v", target, err)
			}
		} else {
			var page displaymodel.IssueSummaryPage
			if err := json.Unmarshal(want.body, &page); err != nil {
				t.Fatalf("decode %s: %v", target, err)
			}
			issues = page.Issues
		}
		holdValuesPastTheCap(t, target, chain, issues)
	}
	refuseRepoPastTheCap(t, handler, trace, mergeBase, generic, chain)
	t.Logf("compared listing answers in %s", time.Since(began))
}

// valuesPastTheCapProject is the project of the chain seedValuesPastTheCap writes.
const valuesPastTheCapProject = "DEEPV"

// seedValuesPastTheCap adds a project DEEPV of parentDepthCap+2
// issues in one chain, each DEEPV-n one link below DEEPV-(n-1), and answers their keys, the root
// first. The root alone holds a priority (1), a repository (acme/deepv-root) and a component
// attachment (`none`, with its reason), and states priority, so each issue of the chain is listed
// under `advances=any` or `advances=none`. Every walk stops parentDepthCap links up, so each issue
// down to the one parentDepthCap links below the root takes all three from the root, and the
// deepest, one link further, takes none of them: it names a repository of its own, so its
// repository walk answers rather than refusing the chain (repoScan.resolve). No write builds a
// chain that deep (refuseParentTooDeep), so the rows go in as SQL, as a direct database write
// leaves them, and the triggers of issue_resolved keep that table as each write commits.
func seedValuesPastTheCap(t *testing.T, database *store.Store, priority string) []string {
	t.Helper()
	ctx := context.Background()
	length := parentDepthCap + 2
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject(valuesPastTheCapProject, length, listGraphStart)})
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, repo, priority, created_by, rank)
		select $1::text || '-' || n, $1::text, n, 'Deep value ' || n, case when n > 1 then $1::text || '-' || (n - 1) end,
		       case when n = 1 then 'acme/deepv-root' when n = $2::int then 'acme/deepv-deepest' end,
		       case when n = 1 then 1 end, $3::jsonb, lpad(n::text, 8, '0')
		from generate_series(1, $2::int) n
		order by n`, valuesPastTheCapProject, length, seededWriter); err != nil {
		t.Fatalf("insert a chain of %d links: %v", length-1, err)
	}
	chain := make([]string, 0, length)
	for n := 1; n <= length; n++ {
		chain = append(chain, seededIssueKey(valuesPastTheCapProject, n))
	}
	if _, err := database.Pool.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', 'The root of a chain past the cap')`, chain[0]); err != nil {
		t.Fatalf("attach the chain's root to no component: %v", err)
	}
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, [][]any{seededAdvancesTuple(chain[0], priority, listGraphStart)})
	return chain
}

// holdValuesPastTheCap fails the test unless each issue of chain that issues lists takes the
// root's priority, repository and component attachment exactly when it sits at most
// parentDepthCap links below the root, which is what main's walk answers the rows of
// seedValuesPastTheCap.
func holdValuesPastTheCap(t *testing.T, target string, chain []string, issues []displaymodel.IssueSummary) {
	t.Helper()
	for _, issue := range issues {
		depth := slices.Index(chain, issue.Key)
		if depth < 0 {
			t.Fatalf("%s lists %s, which is not of the chain", target, issue.Key)
		}
		reaches := depth <= parentDepthCap
		gotPriority := issue.ResolvedPriority != nil && *issue.ResolvedPriority == 1
		gotRepo := issue.ResolvedRepo != nil && *issue.ResolvedRepo == "acme/deepv-root"
		gotComponents := issue.Components.Mode == "none"
		if gotPriority != reaches || gotRepo != reaches || gotComponents != reaches {
			t.Errorf("%s: %s, %d links below the root, takes the root's priority %t, repository %t, components %t; want %t for each",
				target, issue.Key, depth, gotPriority, gotRepo, gotComponents, reaches)
		}
	}
}

// refuseRepoPastTheCap holds the listing to refusing a chain its repository walk cannot finish, as
// main's walk refuses it: once the deepest issue of seedValuesPastTheCap names no repository of
// its own, its walk reaches parentDepthCap links up with no repository and a parent still above,
// and the listing of it must fail as main's text fails (repoScan.resolve), on either plan, rather
// than answer the project's default. The write that clears the repository fires the trigger that
// recomputes the deepest issue's row, which now holds too_deep.
func refuseRepoPastTheCap(t *testing.T, handler http.Handler, trace *speedTrace, mergeBase, generic *server, chain []string) {
	t.Helper()
	ctx := context.Background()
	deepest := chain[len(chain)-1]
	if _, err := mergeBase.deps.Store.Pool.Exec(ctx, `update issues set repo = null where key = $1`, deepest); err != nil {
		t.Fatalf("clear %s's repository: %v", deepest, err)
	}
	target := "/api/v1/issues?advances=none&project=" + valuesPastTheCapProject
	trace.take()
	request := httptest.NewRequestWithContext(context.WithValue(ctx, countedRead{}, true), http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	sent, _ := trace.take()
	listings := slices.DeleteFunc(sent, func(statement speedStatement) bool { return !slices.Contains(listingStatements, statement.sql) })
	if response.Code != http.StatusInternalServerError || len(listings) != 1 {
		t.Fatalf("%s answered %d after sending %d listing statements, want 500 after one: the walk of %s cannot finish", target, response.Code, len(listings), deepest)
	}
	mainErr := func() error {
		main := mainListing(t, listings[0])
		_, err := mergeBase.scanIssueSummaries(ctx, main.sql, main.arguments)
		return err
	}()
	for _, run := range []struct {
		what string
		s    *server
	}{{"its text", mergeBase}, {"its text under the generic plan", generic}} {
		_, err := run.s.scanIssueSummaries(ctx, listings[0].sql, listings[0].arguments)
		if mainErr == nil || err == nil || err.Error() != mainErr.Error() {
			t.Errorf("%s: %s refuses with %v, and main's text with %v; want both to refuse alike", target, run.what, err, mainErr)
		}
	}
}

// seedOriginPastTheCap adds a project DEEP of parentDepthCap+2
// issues in one chain, each DEEP-n one link below DEEP-(n-1), whose root and deepest issue each
// state priority, and answers the deepest and its parent. The climb that decides whether an issue
// above carries a relation stops parentDepthCap links up, as every walk of the chain does, so the
// root, parentDepthCap+1 links above the deepest, carries nothing to it: the deepest originates
// the priority, and `own=true` keeps it. No write builds a chain that deep (refuseParentTooDeep),
// so the rows go in as SQL, as a direct database write leaves them, and the triggers of
// priority_members keep that table as each write commits. The deepest names a repository of its
// own, so its repository walk answers rather than refusing the chain (repoScan.resolve). It stops
// the test unless priority_members holds the deepest's relation as its own and not inherited.
func seedOriginPastTheCap(t *testing.T, database *store.Store, priority string) (deepest, parent string) {
	t.Helper()
	ctx := context.Background()
	const project = "DEEP"
	length := parentDepthCap + 2
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject(project, length, listGraphStart)})
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, repo, created_by, rank)
		select $1::text || '-' || n, $1::text, n, 'Deep ' || n, case when n > 1 then $1::text || '-' || (n - 1) end,
		       case when n = $2::int then 'acme/deep' end, $3::jsonb, lpad(n::text, 8, '0')
		from generate_series(1, $2::int) n
		order by n`, project, length, seededWriter); err != nil {
		t.Fatalf("insert a chain of %d links: %v", length-1, err)
	}
	deepest, parent = seededIssueKey(project, length), seededIssueKey(project, length-1)
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, [][]any{
		seededAdvancesTuple(seededIssueKey(project, 1), priority, listGraphStart),
		seededAdvancesTuple(deepest, priority, listGraphStart),
	})
	var own, inherited bool
	if err := database.Pool.QueryRow(ctx, `select own, inherited from priority_members where priority_id = $1 and issue_key = $2`,
		priority, deepest).Scan(&own, &inherited); err != nil || !own || inherited {
		t.Fatalf("priority_members holds %s's relation to %s as own = %t, inherited = %t (%v), want its own alone", deepest, priority, own, inherited, err)
	}
	return deepest, parent
}

// TestListIssuesOrderMatchesEnUSOnKeysAndRanksThatSortApart holds that over issue keys, ranks and
// priority ids that glibc en_US and byte order ("C") sort apart, the listing's order matches
// main's text byte for byte on both plans, unpaged and paged, walking and resolved. Specifically:
//   - Keys `AB-2` and `AB1-1` sort `AB-2 < AB1-1` in byte order (`-` < `1`) and `AB1-1 < AB-2`
//     under en_US (punctuation ignored on the primary pass: `AB11` < `AB2`);
//   - Ranks `a-b` and `ab`, and `U` and `u`, sort differently under en_US vs byte order (`issues.rank`
//     is collate "C", so byte order governs rank while en_US governs key ties);
//   - Priority ids `ci-fixes` and `cicd` sort `ci-fixes < cicd` in byte order and `cicd < ci-fixes`
//     under en_US, and a row's own and inherited `advances` ids come back in byte order.
//
// The fills of priority_members and issue_resolved have run, so a request that names an
// `advances` key sends the resolved text and one that names none the walking text, and each is
// held to main's.
func TestListIssuesOrderMatchesEnUSOnKeysAndRanksThatSortApart(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()

	var keyOrderDiffers, idOrderDiffers bool
	var collate, provider string
	if err := database.Pool.QueryRow(ctx, `
		select ('AB1-1' < 'AB-2') <> ('AB1-1' collate "C" < 'AB-2' collate "C"),
		       ('cicd' < 'ci-fixes') <> ('cicd' collate "C" < 'ci-fixes' collate "C"),
		       datcollate::text, datlocprovider::text
		from pg_database where datname = current_database()`).Scan(&keyOrderDiffers, &idOrderDiffers, &collate, &provider); err != nil {
		t.Fatalf("check how the database collates AB1-1 and AB-2, and cicd and ci-fixes: %v", err)
	}
	if !keyOrderDiffers {
		t.Fatalf("database collation (%s, provider %s) sorts AB1-1 and AB-2 the same as byte order, so the test cannot detect a dropped en_US key comparison", collate, provider)
	}
	if !idOrderDiffers {
		t.Fatalf("database collation (%s, provider %s) sorts cicd and ci-fixes the same as byte order, so the test cannot detect `advances` ids sorted under it", collate, provider)
	}

	for _, project := range []string{"AB", "AB1"} {
		createTestProject(t, handler, project)
	}
	ciFixes := createTestPriority(t, handler, map[string]any{"id": "ci-fixes", "title": "CI fixes", "owner": "bob"}, "alice").ID
	cicd := createTestPriority(t, handler, map[string]any{"id": "cicd", "title": "CI and CD", "owner": "bob"}, "alice").ID
	create := func(project, title string, more map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, more)
		resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create issue in %s: status=%d body=%s", project, resp.Code, resp.Body.String())
		}
		return decodeBody[model.Issue](t, resp).Key
	}
	// AB-1 states both priorities, and AB1-1 and AB1-3 inherit both from it, AB1-3 stating
	// ci-fixes of its own besides: every issue advances one.
	ab1 := create("AB", "AB first", map[string]any{"advances": []string{cicd, ciFixes}})
	ab2 := create("AB", "AB second", map[string]any{"advances": []string{cicd}})
	ab11 := create("AB1", "AB1 first", map[string]any{"parent": ab1})
	ab12 := create("AB1", "AB1 second", map[string]any{"advances": []string{ciFixes}})
	ab13 := create("AB1", "AB1 third", map[string]any{"parent": ab1, "advances": []string{ciFixes}})
	ab3 := create("AB", "AB third", map[string]any{"advances": []string{cicd}})

	// Tie AB-2 and AB1-1 on identical (status, rank, created_at) so i.key decides their order;
	// place distinct ranks (`U`, `a-b`, `ab`, `u`) on the others so rank collation is exercised too.
	const tiedAt = "2026-10-01T12:00:00Z"
	for _, update := range []struct {
		key, rank string
	}{
		{ab2, "U"},
		{ab11, "U"},
		{ab1, "a-b"},
		{ab12, "ab"},
		{ab13, "u"},
		{ab3, "Z"},
	} {
		if _, err := database.Pool.Exec(ctx,
			`update issues set status = 'todo', rank = $1, created_at = $2 where key = $3`,
			update.rank, tiedAt, update.key); err != nil {
			t.Fatalf("set rank/created_at on %s: %v", update.key, err)
		}
	}
	fillPriorityMembers(t, database)
	fillIssueResolved(t, database)

	trace := &speedTrace{}
	tracedHandler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	mergeBase := &server{deps: Deps{Store: planCacheStore(t, database, "force_custom_plan", 2)}}
	generic := &server{deps: Deps{Store: planCacheStore(t, database, "force_generic_plan", 2)}}

	// Under rank collate "C": "U" < "Z" < "a-b" < "ab" < "u";
	// for the tied "U" pair, en_US puts AB1-1 before AB-2 (byte order would put AB-2 first).
	wantOrder := []string{ab11, ab2, ab3, ab1, ab12, ab13}
	for _, query := range []string{"", "advances=any", "advances=" + cicd + "&advances=" + ciFixes} {
		for _, paging := range []string{"", "limit=50", "limit=2&offset=0", "limit=2&offset=2"} {
			target := "/api/v1/issues"
			if both := strings.Trim(query+"&"+paging, "&"); both != "" {
				target += "?" + both
			}
			want, sent := compareWithMergeBase(t, tracedHandler, trace, mergeBase, generic, target)
			source := listingWalk
			if query != "" {
				source = listingResolved
			}
			if text := listingTextsV1.selectText(false, paging != "", source); sent.sql != text {
				t.Fatalf("%s sent a statement that is not the text it must send with both fills done (source %d)", target, source)
			}
			if (paging == "" || paging == "limit=50") && !slices.Equal(want.keys, wantOrder) {
				t.Fatalf("%s answered keys %v, want %v (en_US tie-break AB1-1 before AB-2, C-order ranks)", target, want.keys, wantOrder)
			}
		}
	}
}

// attachListCorpusComponents attaches every fifth issue; every tenth opts out. An explicit
// attachment has no live IDs on every thirty-fifth issue and also names a retired ID on every fifteenth.
func attachListCorpusComponents(t *testing.T, corpus listCorpus) {
	t.Helper()
	attachListingComponents(t, corpus.database,
		`insert into issue_components (issue_key, mode, reason)
			select key, case when number % 10 = 0 then 'none' else 'explicit' end,
			       case when number % 10 = 0 then 'not architectural' end
			from issues where number % 5 = 0`,
		`insert into issue_component_members (issue_key, project_key, component_id)
			select i.key, i.project_key, c.id
			from issues i join issue_components ic on ic.issue_key = i.key and ic.mode = 'explicit'
			cross join unnest(array['webapp', 'web-ui', 'daemon']) with ordinality c(id, place)
			where c.place <= i.number % 3 + 1 and i.number % 35 <> 0
			union all
			select i.key, i.project_key, 'retired-part'
			from issues i join issue_components ic on ic.issue_key = i.key and ic.mode = 'explicit'
			where i.number % 15 = 0`)
}

// attachListGraphComponents keeps a same-project inheritance, an override to none, an
// explicit attachment with an unknown ID and one with only unknown IDs. The attachment of
// PRD01-5 must not reach PRD02-1, its child in another project.
func attachListGraphComponents(t *testing.T, database *store.Store) {
	t.Helper()
	attachListingComponents(t, database,
		`insert into issue_components (issue_key, mode, reason) values
			('PRD01-5', 'explicit', null), ('PRD01-10', 'none', 'not architectural'),
			('PRD01-15', 'explicit', null), ('PRD01-35', 'explicit', null)`,
		`insert into issue_component_members (issue_key, project_key, component_id) values
			('PRD01-5', 'PRD01', 'web-ui'), ('PRD01-5', 'PRD01', 'webapp'), ('PRD01-5', 'PRD01', 'daemon'),
			('PRD01-15', 'PRD01', 'webapp'), ('PRD01-15', 'PRD01', 'retired-part'),
			('PRD01-35', 'PRD01', 'retired-part')`)
}

// The component IDs must sort differently in the database and in byte order, so the listing
// comparison can detect the wrong order. Vacuum and analyze now so autovacuum cannot change
// the plan mid-measurement by analyzing a table between reads.
func attachListingComponents(t *testing.T, database *store.Store, attachments, members string) {
	t.Helper()
	var weighsPunctuationLast bool
	var collate, provider string
	if err := database.Pool.QueryRow(context.Background(), `
		select 'webapp' < 'web-ui', datcollate::text, datlocprovider::text
		from pg_database where datname = current_database()`).Scan(&weighsPunctuationLast, &collate, &provider); err != nil {
		t.Fatalf("read how the test database sorts web-ui and webapp: %v", err)
	}
	if !weighsPunctuationLast {
		t.Fatalf("the test database (datcollate %s, datlocprovider %s) sorts web-ui before webapp, as byte order does, so the pair cannot show an array sorted in byte order", collate, provider)
	}
	t.Logf("the test database (datcollate %s, datlocprovider %s) sorts webapp before web-ui, and byte order the other way", collate, provider)
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			select key, 1, 'acme/' || lower(key), 'main', 1, '{"kind":"system","id":"test"}'::jsonb from projects`,
		`insert into architecture_snapshots (project_key, commit, files) select key, 'c1', '{}'::jsonb from projects`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select s.project_key, c.id, 'Component ' || c.id, '', null, s.id, 1
			from architecture_snapshots s cross join unnest(array['api', 'daemon', 'web-ui', 'webapp']) c(id)`,
		attachments,
		members,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("write component attachments: %v", err)
		}
	}
	if _, err := database.Pool.Exec(context.Background(),
		"vacuum (analyze) architecture_sources, architecture_snapshots, components, issue_components, issue_component_members, issue_resolved"); err != nil {
		t.Fatalf("vacuum and analyze component tables: %v", err)
	}
}

// listAnswer is one listing answer: the bytes the route writes for it, its issues' keys in
// order, and the count of every issue its filters match. The server's answer carries its keys and
// count only where its bytes are not the merge base's (compareWithMergeBase).
type listAnswer struct {
	body  []byte
	keys  []string
	total int
}

// compareWithMergeBase makes one request of the server, runs main's text at 8d354c25 of the listing
// statement it sent (mainListing, on mergeBase's connections) and the statement it sent under the
// generic plan (on generic's), and holds the server's answer and the generic plan's to main's,
// byte for byte. Where the server sent a page of one priority's issues (priorityPageQuery), main's
// answer carries the next_after the server's must: the cursor of its last row where more rows
// follow it (listStatementAnswer). It answers main's answer, and the statement the server sent with
// its arguments.
func compareWithMergeBase(t *testing.T, handler http.Handler, trace *speedTrace, mergeBase, generic *server, target string) (listAnswer, speedStatement) {
	t.Helper()
	response, listing := listingRequest(t, handler, trace, target)
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	page, err := parseIssuePage(parsed.Query())
	if err != nil {
		t.Fatalf("read the page of %s: %v", target, err)
	}
	main, priorityPage := mainListing(t, listing), isPriorityListingText(listing.sql)
	want := listStatementAnswer(t, mergeBase, main.sql, main.arguments, page, priorityPage)
	served := listAnswer{body: response.Body.Bytes()}
	if !bytes.Equal(served.body, want.body) {
		// Only holdToAnswer's failure message reads the served answer's keys and count, so its
		// body is decoded only where it differs: an unpaged answer can hold every issue of the
		// corpus, and decoding it is work no passing comparison reads.
		served = answerOf(t, served.body, page != nil)
	}
	holdToAnswer(t, target, "the server's answer", "the merge base's", served, want)
	holdToAnswer(t, target, "the answer of its text under the generic plan", "the merge base's",
		listStatementAnswer(t, generic, listing.sql, listing.arguments, page, priorityPage), want)
	return want, listing
}

// listStatementAnswer runs one listing statement on s's connections, through the scan the route
// reads it with, and encodes the rows as the route writes them: the page it cut beside its count,
// or every row. A page of one priority's issues (nextAfter) carries the cursor of its last row as
// next_after where more rows follow: where the statement is that page's own (priorityPageQuery),
// as it answers, and where it is a listing text read from the same page's offset, where the page
// ends before the count does.
func listStatementAnswer(t *testing.T, s *server, statement string, arguments []any, page *issuePage, nextAfter bool) listAnswer {
	t.Helper()
	var (
		issues []displaymodel.IssueSummary
		total  int
		more   bool
		err    error
	)
	switch {
	case isPriorityListingText(statement):
		issues, total, more, err = s.scanPriorityPage(context.Background(), statement, arguments, page)
	case page != nil:
		issues, total, err = s.scanIssuePage(context.Background(), statement, arguments)
		more = page.offset+len(issues) < total
	default:
		issues, err = s.scanIssueSummaries(context.Background(), statement, arguments)
		total = len(issues)
	}
	if err != nil {
		t.Fatalf("run the listing statement: %v", err)
	}
	response := httptest.NewRecorder()
	if page != nil {
		answer := page.holding(issues, total)
		if nextAfter && more && len(issues) > 0 {
			answer.NextAfter = priorityPageCursorOf(issues[len(issues)-1])
		}
		WriteJSON(response, http.StatusOK, answer)
	} else {
		WriteJSON(response, http.StatusOK, issues)
	}
	answer := listAnswer{body: response.Body.Bytes(), total: total}
	for _, issue := range issues {
		answer.keys = append(answer.keys, issue.Key)
	}
	return answer
}

// answerOf reads the bytes, keys and count of an answer the route wrote.
func answerOf(t *testing.T, body []byte, paged bool) listAnswer {
	t.Helper()
	var issues []displaymodel.IssueSummary
	total := 0
	if paged {
		var page displaymodel.IssueSummaryPage
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decode a page of the listing: %v", err)
		}
		issues, total = page.Issues, page.Total
	} else {
		if err := json.Unmarshal(body, &issues); err != nil {
			t.Fatalf("decode the listing: %v", err)
		}
		total = len(issues)
	}
	keys := []string{}
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	return listAnswer{body: body, keys: keys, total: total}
}

// holdToAnswer fails the test when got is not want's bytes, naming the issues one answers and
// the other does not, and where the bytes first part. base names whose answer want is: "the merge
// base's" or "the walking text's".
func holdToAnswer(t *testing.T, target, what, base string, got, want listAnswer) {
	t.Helper()
	if bytes.Equal(got.body, want.body) {
		return
	}
	missing, extra := []string{}, []string{}
	for _, key := range want.keys {
		if !slices.Contains(got.keys, key) {
			missing = append(missing, key)
		}
	}
	for _, key := range got.keys {
		if !slices.Contains(want.keys, key) {
			extra = append(extra, key)
		}
	}
	at := 0
	for at < min(len(got.body), len(want.body)) && got.body[at] == want.body[at] {
		at++
	}
	excerpt := func(body []byte) string { return string(body[max(at-80, 0):min(at+160, len(body))]) }
	t.Errorf("%s: %s is not %s bytes: %d issues of %d against %d of %d; missing from it %v, not in %s %v; the bytes part at %d:\n got  %s\n want %s",
		target, what, base, len(got.keys), got.total, len(want.keys), want.total, missing, base, extra, at, excerpt(got.body), excerpt(want.body))
}
