package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const mainListingProgressGrouped = `left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key`

// mainListingAtCut is main's text of a listing at a cut from before the lists read an untouched
// issue from its row: it builds every issue from its events before it filters one.
func mainListingAtCut(projectFilter, order string, paged bool) string {
	filters := strings.Replace(issueListFilters, issueListProjectFilter, projectFilter, 1)
	rowColumns, rows, seed, from := issueListRowColumns, "filtered", "filtered i", "filtered i"
	pageTerms, total, progress := "", "", mainListingProgressGrouped
	if paged {
		rowColumns, rows, seed = `i.key, i.status, i.rank, i.created_at`, "listed", "subjects s join issues i on i.key = s.key"
		from, progress = "listed join issues i on i.key = listed.key", issueProgressLateralAtCut
		total = "(select count(*) from filtered) as total, listed.in_page,\n"
		pageTerms = `, page as (
		select i.key from filtered i
		order by ` + order + `
		limit $18 offset $19
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select f.key from filtered f limit 1), false where not exists (select 1 from page)
	)`
	}
	reads := listingReadsAtCut
	chain := refs.IssueComponentChainOn(listingChainAtCut)
	values := strings.Replace(reads.valueTerms, refs.IssueComponentOwnerTermsByKey(chain), refs.IssueComponentOwnerTerms(chain), 1)
	priorities := `priority_candidates as (
		select i.key from issues i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + issueListOpenFilter + `
	), ` + refs.IssuePriorityTermsOver("priority_candidates", "priority_inherited") + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
	return `with recursive ` + reads.filterTerms + `, ` + priorities + `, filtered as (
		select ` + rowColumns + `
		from issues i
		` + filters + `
	)` + pageTerms + `, subjects as (
		select key from ` + rows + `
	), ` + refs.IssueChainTerm(listingChainAtCut, seed) + `, ` + reads.advancesTerms + `, ` + values + `
	select ` + total + issueSummaryColumns(issueAdvancesColumns, reads.values) + `
	from ` + from + `
	` + issueSummaryJoins(reads.values, progress, issueMovedJoin) + `
	order by ` + order
}

func mainAtCutListing() string {
	return strings.Replace(mainListingAtCut(issueListProjectFilter, issueListOrder, true), issueProgressLateralAtCut, mainListingProgressGrouped, 1)
}

func withListingCut(args []any, cut asof.Cut) []any {
	return slices.Insert(slices.Clone(args), issueListFiltersParameters, any(cut.Time()))
}

func listingAtCutPageArgs(project string, limit, offset int) []any {
	return []any{
		project, []string{}, "", nil, []string{}, false, []int16{}, false,
		nil, nil, []string{}, false, false, false, false, "", "",
		limit, offset,
	}
}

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

var listingNoiseTables = []string{"issues", "events", "issue_links"}

func vacuumCutTables(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) `+strings.Join(listingNoiseTables, ", ")); err != nil {
		t.Fatalf("vacuum and analyze the tables the bulk writes: %v", err)
	}
}

// TestAListAtACutAnswersWhatItAnsweredFromTheEventsAlone holds each filter, order and page of a
// list at a cut to the statement that built every issue from its events, at a cut that some issues
// changed after and at one that none did. Two issues' rows hold another closing time than their
// events, as rows in production do, one an earlier and one a later, and each filter of the closing
// time falls between the two times of one of them. Of a page past the last issue only the total is
// held: its one row holds whichever issue comes first, which the API does not show.
func TestAListAtACutAnswersWhatItAnsweredFromTheEventsAlone(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	const project, other = "AOLT", "AOLU"
	for _, key := range []string{project, other} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "A list at a cut " + key}, "alice")
	}
	patch := func(key string, body map[string]any) {
		t.Helper()
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
	}
	parent := createAtCutIssue(t, handler, project, "A parent", map[string]any{"priority": 1, "labels": []string{"Bug"}})
	newParent := createAtCutIssue(t, handler, project, "Another parent", nil)
	keys := []string{}
	for index := range 8 {
		fields := map[string]any{"labels": []string{"bug", "Legion"}[:index%3]}
		if index%2 == 0 {
			fields["parent"] = parent
		}
		if index%4 == 1 {
			fields["priority"] = 2
		}
		keys = append(keys, createAtCutIssue(t, handler, []string{project, project, project, other}[index%4], fmt.Sprintf("Issue %d", index), listFieldsIn(index%4 == 3, fields)))
	}
	abroad := createAtCutIssue(t, handler, other, "A parent of another project", map[string]any{"priority": 1})
	between := createAtCutIssue(t, handler, project, "A parent with no priority of its own", map[string]any{"parent": abroad})
	below := []string{}
	for index := range 3 {
		below = append(below, createAtCutIssue(t, handler, project, fmt.Sprintf("Two below the other project %d", index), map[string]any{"parent": between}))
	}
	patch(keys[0], map[string]any{"status": "done"})
	patch(keys[5], map[string]any{"status": "done"})
	patch(keys[2], map[string]any{"status": "in_progress"})
	first := cutAfterSettling(t, database, settle)
	patch(keys[1], map[string]any{"status": "todo", "labels": []string{"bug"}})
	patch(keys[2], map[string]any{"parent": newParent})
	patch(keys[2], map[string]any{"status": "done"})
	patch(keys[4], map[string]any{"priority": 1, "labels": []string{}})
	patch(parent, map[string]any{"priority": 3})
	late := createAtCutIssue(t, handler, project, "Created after the first cut", map[string]any{"parent": parent, "labels": []string{"bug"}})
	patch(abroad, map[string]any{"priority": 2})
	patch(between, map[string]any{"parent": newParent})
	patch(below[0], map[string]any{"parent": late})
	patch(below[1], map[string]any{"parent": nil})
	second := cutAfterSettling(t, database, settle)
	closedAs := func(key, moved string) time.Time {
		t.Helper()
		var closed time.Time
		if err := database.Pool.QueryRow(t.Context(), `update issues i set closed_at = i.closed_at + $2::interval from issues was
			where i.key = $1 and was.key = i.key returning was.closed_at`, key, moved).Scan(&closed); err != nil {
			t.Fatalf("move the closing time of %s: %v", key, err)
		}
		return closed
	}
	beforeOne, afterOther := closedAs(keys[0], "-4 seconds").Add(-2*time.Second), closedAs(keys[5], "4 seconds").Add(2*time.Second)

	filters := []struct {
		name string
		set  func(args []any)
	}{
		{"no filter", func([]any) {}},
		{"one status", func(args []any) { args[1] = []string{"done"} }},
		{"one parent", func(args []any) { args[2] = parent }},
		{"changed since the first cut", func(args []any) { args[3] = first.Time() }},
		{"one label", func(args []any) {
			labels := []string{labelKey("bug")}
			args[4] = labels
			args[15], args[16] = labelFoldMap(labels)
		}},
		{"open", func(args []any) { args[5] = true }},
		{"one priority, inherited too", func(args []any) { args[6] = []int16{1} }},
		{"no priority, open", func(args []any) { args[7], args[5] = true, true }},
		{"closed since", func(args []any) { args[8] = beforeOne }},
		{"closed before", func(args []any) { args[9] = afterOther }},
	}
	reached := map[string]bool{}
	for index, cut := range []asof.Cut{first, second} {
		for _, texts := range []struct {
			name, projectFilter, order, project string
			head                                listingTexts
		}{
			{"every project", issueListProjectFilter, issueListOrder, "", listingTextsV1},
			{"one project", issueListProjectFilter, issueListOrder, project, listingTextsV1},
			{"one project in the board order", `(i.project_key = $1::text)`, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), project, rankProjectListingsV1},
		} {
			for _, filter := range filters {
				for _, page := range [][2]int{{0, 0}, {3, 0}, {3, 2}, {3, 90}} {
					paged := page[0] > 0
					args := listingAtCutPageArgs(texts.project, page[0], page[1])
					filter.set(args)
					headText := texts.head.pagedAtCut
					if !paged {
						args, headText = args[:issueListFiltersParameters], texts.head.atCut
					}
					head := atCutListingRows(t, database, boundAtCut(t, headText, cut), withListingCut(args, cut))
					main := atCutListingRows(t, database, boundAtCut(t, mainListingAtCut(texts.projectFilter, texts.order, paged), cut), args)
					if paged {
						head, main = listingPage(head), listingPage(main)
					}
					requireSameAnswers(t, fmt.Sprintf("%s, %s, page %v, at cut %d", texts.name, filter.name, page, index+1), head, main)
					reached[filter.name] = reached[filter.name] || len(main) > 0
				}
			}
		}
	}
	for _, filter := range filters {
		if !reached[filter.name] {
			t.Errorf("the filter %q answered no issue at any cut: the fixture did not reach the comparison", filter.name)
		}
	}
}

func listingPage(rows []string) []string {
	shown := slices.Clone(rows)
	for index, row := range rows {
		if fields := strings.Fields(row); fields[1] == "false" {
			shown[index] = fields[0] + " and no issue"
		}
	}
	return shown
}

func listFieldsIn(alone bool, fields map[string]any) map[string]any {
	if alone {
		delete(fields, "parent")
	}
	return fields
}

// TestAListAtACutBuildsNoIssueThatNobodyTouched: a filtered list at a cut reads no more rows of
// events once its project has thousands more issues that it does not list, with their parents, and
// that nobody touched since the cut. The first count is of a project that already holds as many. It
// counts events alone, since the list filters the rows of its whole project's issues. Nor does a list
// by priority read more of them once two parents that did change, one above the other, have thousands
// more children, or once issues reach a changed parent that it does not list from another height: it
// builds each parent once. Nor does the filter by priority build an issue that changed a second time.
func TestAListAtACutBuildsNoIssueThatNobodyTouched(t *testing.T) {
	t.Parallel()
	recorder := &eventReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, tracer: recorder})
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	const project = "AOLW"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A long project"}, "alice")
	parent := createAtCutIssue(t, handler, project, "A parent", map[string]any{"labels": []string{"legion"}, "priority": 1})
	for index := range 3 {
		key := createAtCutIssue(t, handler, project, fmt.Sprintf("A listed issue %d", index), map[string]any{"parent": parent, "labels": []string{"legion"}})
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, "alice")
	}
	top := createAtCutIssue(t, handler, project, "A parent that changes after the cut", nil)
	changed := createAtCutIssue(t, handler, project, "A child of it that changes too", map[string]any{"parent": top})
	const abroad = "AOLV"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": abroad, "name": "The project of some parents"}, "alice")
	outside := createAtCutIssue(t, handler, abroad, "A parent outside that changes after the cut", nil)
	oneBelow := createAtCutIssue(t, handler, abroad, "One below it", map[string]any{"parent": outside})
	twoBelow := createAtCutIssue(t, handler, abroad, "Another below it", map[string]any{"parent": outside})
	threeBelow := createAtCutIssue(t, handler, abroad, "Below the other", map[string]any{"parent": twoBelow})
	createAtCutIssue(t, handler, project, "Two below the parent outside", map[string]any{"parent": oneBelow})
	cut := cutAfterSettling(t, database, settle)
	template := readCutBulkTemplate(t, database)
	next := 1001
	lists := "/api/v1/issues?project=" + project
	requireNoMoreWork(t, []string{
		lists + "&open=true&label=legion", lists + "&priority=1", lists + "&open=true&priority=1&limit=50", lists + "&parent=" + parent, lists + "&status=in_progress", lists + "&status=in_progress&limit=50",
		"/api/v1/issues?label=legion&limit=2&order=rank",
	}, 0, func(target string) rowsRead {
		return recorder.readAtTheCut(t, handler, database, target, cut, "events")
	}, func() {
		cutBulk{project: project, first: next, count: 2000, title: `'An unlisted issue ' || n`, states: []cutBulkState{
			{at: cut.Literal() + ` - interval '3 hours'`, parent: groupParent(project, next), blocked: `'{}'::text[]`},
		}}.write(t, database, template)
		next += 2000
		vacuumCutTables(t, database)
	})

	for _, key := range []string{top, changed, outside} {
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": "Changed after the cut"}, "alice")
	}
	settle()
	requireNoMoreWork(t, []string{
		lists + "&priority=1", lists + "&priority=3&limit=50", "/api/v1/issues?priority=3&limit=50",
	}, 0, func(target string) rowsRead {
		return recorder.readAtTheCut(t, handler, database, target, cut, "events")
	}, func() {
		cutBulk{project: project, first: next, count: 2000, title: `'A child of a changed parent ' || n`, states: []cutBulkState{
			{at: cut.Literal() + ` - interval '3 hours'`, parent: `'` + changed + `'`, blocked: `'{}'::text[]`},
		}}.write(t, database, template)
		next += 2000
		vacuumCutTables(t, database)
	})

	children := 0
	requireNoMoreWork(t, []string{lists + "&priority=3&limit=50"}, 0, func(target string) rowsRead {
		return recorder.readAtTheCut(t, handler, database, target, cut, "events")
	}, func() {
		if children > 0 {
			cutBulk{project: project, first: next, count: children, title: `'Three below the parent outside ' || n`, states: []cutBulkState{
				{at: cut.Literal() + ` - interval '3 hours'`, parent: `'` + threeBelow + `'`, blocked: `'{}'::text[]`},
			}}.write(t, database, template)
		}
		children = 5
		vacuumCutTables(t, database)
	})

	cutBulk{project: project, first: next + children, count: 2000, title: `'An issue that changes after the cut ' || n`, states: []cutBulkState{
		{at: cut.Literal() + ` - interval '3 hours'`, parent: `null`, blocked: `'{}'::text[]`},
		{at: cut.Literal() + ` + interval '1 second'`, parent: `null`, blocked: `'{}'::text[]`},
	}}.write(t, database, template)
	vacuumCutTables(t, database)
	every := recorder.readAtTheCut(t, handler, database, lists+"&limit=50", cut, "events")
	if every.rows < 2000 {
		t.Fatalf("a list of a project where 2,000 issues changed since the cut read %.0f rows of events, want each of them built", every.rows)
	}
	for _, filter := range []string{"&priority=2&limit=50", "&priority=2&open=true&limit=50"} {
		if filtered := recorder.readAtTheCut(t, handler, database, lists+filter, cut, "events"); filtered.rows > every.rows {
			t.Errorf("the list with %s read %.0f rows of events and the list without %.0f: it builds an issue that changed more than once\n%s",
				filter, filtered.rows, every.rows, strings.Join(filtered.scans, "\n"))
		}
	}
}

// TestAListAtACutReadsNoAskOrDocumentOfAnotherIssue: a list of hundreds of issues at a cut reads no
// more rows of asks and of artifacts once issues that it does not list have thousands more of them.
// For so many issues the planner can take a read of a whole table to be the cheaper join.
func TestAListAtACutReadsNoAskOrDocumentOfAnotherIssue(t *testing.T) {
	t.Parallel()
	recorder := &eventReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, tracer: recorder})
	const project, other = "AOLQ", "AOLR"
	for key, name := range map[string]string{project: "A project with a long list", other: "The project of the other issues"} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": name}, "alice")
	}
	listed := createAtCutIssue(t, handler, project, "A listed issue", nil)
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+listed, map[string]any{"status": "in_progress"}, "alice")
	cut := cutAfterSettling(t, database, func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	})
	template := readCutBulkTemplate(t, database)
	standing := []cutBulkState{{at: cut.Literal() + ` - interval '3 hours'`, parent: `null`, blocked: `'{}'::text[]`}}
	seed := func(project, title string, first, count int) {
		cutBulk{project: project, first: first, count: count, title: title, states: standing}.write(t, database, template)
		seedExec(t, database, "a document of each", `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
			select key, project_key, 'spec', 'spec.md', 'doc', true, created_by, created_at from issues where project_key = $1 and number >= $2`, project, first)
		seedExec(t, database, "an ask of each", `with asked as (
				insert into asks (id, issue_key, author, question, created_at, state)
				select gen_random_uuid(), key, '{"kind":"session","id":"another-agent"}', 'A question?', $3::timestamptz, 'open'
				from issues where project_key = $1 and number >= $2 returning id, issue_key, author, question, created_at
			)
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select issue_key, 2, 'ask.opened', author, jsonb_build_object('id', id, 'issue_key', issue_key, 'author', author, 'question', question,
				'options', '[]'::jsonb, 'created_at', created_at, 'state', 'open'), false, created_at, created_at
			from asked`, project, first, cut.Time().Add(-2*time.Hour))
	}
	seed(project, `'A listed issue ' || n`, 1001, 300)
	next := 1001
	lists := "/api/v1/issues?project=" + project
	requireNoMoreWork(t, []string{lists + "&limit=250", lists}, 0, func(target string) rowsRead {
		return recorder.readAtTheCut(t, handler, database, target, cut, "asks", "artifacts")
	}, func() {
		seed(other, `'An unlisted issue ' || n`, next, 4000)
		next += 4000
		vacuumCutTables(t, database)
		if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) asks, artifacts`); err != nil {
			t.Fatal(err)
		}
	})
}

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
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"parent": parentB}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice")
	cut := cutAfterSettling(t, database, settle)

	head := boundAtCut(t, listingTextsV1.pagedAtCut, cut)
	oracle := boundAtCut(t, mainAtCutListing(), cut)
	args := listingAtCutPageArgs(project, 50, 0)
	headArgs := withListingCut(args, cut)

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
	headBefore, _ := sharedBlocks(t, database, head, headArgs...)
	oracleBefore, _ := sharedBlocks(t, database, oracle, args...)
	t.Logf("before the noise: %d issues; the listing read %.0f shared blocks, the grouped oracle %.0f", issues, headBefore, oracleBefore)

	each := 5*int(issues) + 1
	seed("AOLN", int(boundedSeedIssues)+1, each)
	seed("AOLM", 1, each)
	vacuumCutTables(t, database)
	issuesAfter := countRows(t, database, `select count(*) from issues`)
	if issuesAfter-issues < 10*issues {
		t.Fatalf("the noise added %d issues, fewer than ten times the %d before it", issuesAfter-issues, issues)
	}
	requireLastEventsCurrent(t, database)
	headAfter, _ := sharedBlocks(t, database, head, headArgs...)
	oracleAfter, _ := sharedBlocks(t, database, oracle, args...)
	t.Logf("after the noise: %d issues; the listing read %.0f shared blocks, the grouped oracle %.0f", issuesAfter, headAfter, oracleAfter)

	requireSameAnswers(t, "the listing of "+project+" at the cut after the noise",
		atCutListingRows(t, database, head, headArgs), atCutListingRows(t, database, oracle, args))

	// The allowance is under a third of what a sequential scan of the issues heap gains over the
	// noise: at a seed of 1,500 issues the heap grows from 307 blocks to 828.
	bound := func(before float64) float64 { return before + boundedSeedIssues/10 }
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
