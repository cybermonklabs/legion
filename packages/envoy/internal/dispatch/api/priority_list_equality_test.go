package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAPriorityListAnswersAsTheMergeBaseAnswers checks that the optimized listing gives the
// same bytes as the merge base's text. Over the corpus of production's counts (seedListCorpus),
// with component attachments of every kind (attachListCorpusComponents), each request below is
// made of the server, and the listing statement it sends is run again with the same arguments
// twice: in main's text of the same statement at 8d354c25, the commit this change is built on
// (mainListingText, frozen in testdata letter for letter, so no part of this change is on both
// sides), on a connection that plans each run for its arguments, and in its own text on one
// generic plan. The answer the server wrote, and the generic plan's answer encoded as the server
// encodes it, must each be the bytes of main's answer.
//
// The requests are the `advances` filter in every form the route takes (one id, two, none, any, a
// keyword beside an id, the id of a priority that is gone and one no priority carries) and every
// filter the existing listIssues tests drive, each alone and beside it, unpaged and on two pages,
// and a page past the end. A comparison of two empty answers proves nothing, so each request
// whose filter can match must answer an issue in main's text, and the counts the corpus was built
// to must hold there: listCorpusLargest issues under the largest priority, listCorpusLargestOpen
// of them open, listCorpusAdvancing under any and the rest under none.
func TestAPriorityListAnswersAsTheMergeBaseAnswers(t *testing.T) {
	t.Parallel()
	listAnswersAsTheMergeBaseAnswers(t, true)
}

// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill is the same comparison over a
// deployment whose fill of priority_members has not recorded itself done, so the server sends the
// walking texts: the listing must answer the same bytes on either side of the fill.
func TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill(t *testing.T) {
	t.Parallel()
	listAnswersAsTheMergeBaseAnswers(t, false)
}

// listAnswersAsTheMergeBaseAnswers is the comparison of both, with the fill's record written to
// filled before the server's first read and the statement the server sends held to the stored
// text where filled is set and to the walking one where it is not.
func listAnswersAsTheMergeBaseAnswers(t *testing.T, filled bool) {
	t.Helper()
	corpus := seedListCorpus(t)
	ctx := context.Background()
	if _, err := corpus.database.Pool.Exec(ctx, `update priority_members_fill set done = $1`, filled); err != nil {
		t.Fatalf("write the fill of priority_members done = %t: %v", filled, err)
	}
	attachListCorpusComponents(t, corpus)
	t.Log(corpus.String())
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: corpus.database, tracer: trace, identity: headerIdentity(corpus.database)})
	if got := served.priorityMembersFilled(ctx); got != filled {
		t.Fatalf("the server reads the fill of priority_members done = %t, want %t", got, filled)
	}
	path, wantText, wantPagedText := "walking", listIssuesQuery, listIssuesPageQuery
	if filled {
		path, wantText, wantPagedText = "stored", listIssuesStoredQuery, listIssuesPageStoredQuery
	}
	for _, check := range []struct{ target, text string }{
		{"/api/v1/issues?advances=" + corpus.priorities[0], wantText},
		{"/api/v1/issues?advances=" + corpus.priorities[0] + "&limit=50", wantPagedText},
	} {
		if _, sent := listingRequest(t, handler, trace, check.target); sent.sql != check.text {
			t.Fatalf("%s sent a statement that is not the %s text it must send with the fill done = %t", check.target, path, filled)
		}
	}
	mergeBase := &server{deps: Deps{Store: planCacheStore(t, corpus.database, "force_custom_plan", 4)}}
	generic := &server{deps: Deps{Store: planCacheStore(t, corpus.database, "force_generic_plan", 4)}}

	largest, second, third := corpus.priorities[0], corpus.priorities[1], corpus.priorities[2]
	moment := func(place int) string {
		return url.QueryEscape(corpus.start.Add(time.Duration(place) * time.Minute).Format(time.RFC3339))
	}
	for _, filter := range []struct {
		query string
		// total is the count the merge base's answer must carry, 0 for any count above none, and
		// empty marks a filter that matches no issue.
		total int
		empty bool
	}{
		{query: ""},
		{query: "project=PRD02"},
		{query: "status=in_progress"},
		{query: "status=todo&status=backlog"},
		{query: "parent=" + corpus.parents[0]},
		{query: "parent=" + corpus.parents[1]},
		{query: "updated_since=" + moment(listCorpusIssues/2)},
		{query: "label=alpha"},
		{query: "label=alpha&label=beta"},
		{query: "open=true"},
		{query: "priority=1"},
		{query: "priority=none"},
		{query: "priority=0&priority=none"},
		{query: "closed_since=" + moment(listCorpusIssues/3) + "&closed_before=" + moment(2*listCorpusIssues/3)},
		{query: "advances=" + largest, total: listCorpusLargest},
		{query: "advances=" + largest + "&open=true", total: listCorpusLargestOpen},
		{query: "advances=" + largest + "&advances=" + second},
		{query: "advances=none", total: listCorpusIssues - listCorpusAdvancing},
		{query: "advances=any", total: listCorpusAdvancing},
		{query: "advances=none&advances=" + third},
		{query: "advances=any&advances=" + third, total: listCorpusAdvancing},
		{query: "advances=none&advances=any", total: listCorpusIssues},
		{query: "advances=" + corpus.gone, empty: true},
		{query: "advances=no-such-priority", empty: true},
		{query: "advances=" + largest + "&open=true&status=in_progress"},
		{query: "advances=none&project=PRD03"},
		{query: "advances=any&label=alpha&priority=2"},
		{query: "advances=" + largest + "&parent=" + corpus.parents[0]},
		{query: "advances=none&parent=" + corpus.parents[1]},
		{query: "advances=" + largest + "&updated_since=" + moment(listCorpusIssues/2)},
		{query: "advances=any&closed_since=" + moment(listCorpusIssues/3) + "&closed_before=" + moment(2*listCorpusIssues/3)},
		{query: "pinned=true"},
		{query: "pinned=true&advances=" + largest},
		{query: "pinned=true&advances=none"},
		{query: "moved=true&status=backlog&advances=" + largest},
		{query: "advances=" + largest + "&own=true"},
		{query: "advances=any&own=true"},
		{query: "advances=none&own=true", empty: true},
		{query: "advances=any&own=true&status=backlog&status=icebox&moved=true"},
	} {
		for _, paging := range []string{"", "limit=50", "limit=50&offset=100"} {
			if filter.query == "" && paging == "" {
				// Every issue resolved, three times over, proves nothing the paged reads do not.
				continue
			}
			target := "/api/v1/issues?" + strings.Trim(filter.query+"&"+paging, "&")
			want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic, target)
			switch {
			case filter.empty && want.total != 0:
				t.Errorf("%s answers %d issues in the merge base's text, want none", target, want.total)
			case !filter.empty && want.total == 0:
				t.Errorf("%s answers no issue in the merge base's text, so its comparison proves nothing", target)
			case filter.total != 0 && want.total != filter.total:
				t.Errorf("%s answers %d issues in the merge base's text, want the corpus's %d", target, want.total, filter.total)
			}
		}
	}
	if want, _ := compareWithMergeBase(t, handler, trace, mergeBase, generic,
		fmt.Sprintf("/api/v1/issues?advances=%s&limit=50&offset=%d", largest, listCorpusLargest+2)); want.total != listCorpusLargest || len(want.keys) != 0 {
		t.Errorf("a page past the end answers %d issues of %d in the merge base's text, want none of %d", len(want.keys), want.total, listCorpusLargest)
	}
}

// TestListIssuesOrderMatchesEnUSOnKeysAndRanksThatSortApart holds condition 4 of
// dispatch://INFRA-1098/comment/eab8982d-c5b6-4ce4-b7d0-6faa8b1a6e21: over issue keys and ranks
// that glibc en_US and byte order ("C") sort apart, the listing's order matches main's text byte
// for byte on both plans, unpaged and paged. Specifically:
//   - Keys `AB-2` and `AB1-1` sort `AB-2 < AB1-1` in byte order (`-` < `1`) and `AB1-1 < AB-2`
//     under en_US (punctuation ignored on the primary pass: `AB11` < `AB2`);
//   - Ranks `a-b` and `ab`, and `U` and `u`, sort differently under en_US vs byte order (`issues.rank`
//     is collate "C", so byte order governs rank while en_US governs key ties).
func TestListIssuesOrderMatchesEnUSOnKeysAndRanksThatSortApart(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()

	var keyOrderDiffers bool
	var collate, provider string
	if err := database.Pool.QueryRow(ctx, `
		select ('AB1-1' < 'AB-2') <> ('AB1-1' collate "C" < 'AB-2' collate "C"),
		       datcollate::text, datlocprovider::text
		from pg_database where datname = current_database()`).Scan(&keyOrderDiffers, &collate, &provider); err != nil {
		t.Fatalf("check how the database collates AB1-1 and AB-2: %v", err)
	}
	if !keyOrderDiffers {
		t.Fatalf("database collation (%s, provider %s) sorts AB1-1 and AB-2 the same as byte order, so the test cannot detect a dropped en_US key comparison", collate, provider)
	}

	for _, project := range []string{"AB", "AB1"} {
		createTestProject(t, handler, project)
	}
	create := func(project, title string) string {
		t.Helper()
		resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "force": true,
		}, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create issue in %s: status=%d body=%s", project, resp.Code, resp.Body.String())
		}
		return decodeBody[model.Issue](t, resp).Key
	}
	ab1 := create("AB", "AB first")
	ab2 := create("AB", "AB second")
	ab11 := create("AB1", "AB1 first")
	ab12 := create("AB1", "AB1 second")
	ab13 := create("AB1", "AB1 third")
	ab3 := create("AB", "AB third")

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

	trace := &speedTrace{}
	tracedHandler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	mergeBase := &server{deps: Deps{Store: planCacheStore(t, database, "force_custom_plan", 2)}}
	generic := &server{deps: Deps{Store: planCacheStore(t, database, "force_generic_plan", 2)}}

	// Under rank collate "C": "U" < "Z" < "a-b" < "ab" < "u";
	// for the tied "U" pair, en_US puts AB1-1 before AB-2 (byte order would put AB-2 first).
	wantOrder := []string{ab11, ab2, ab3, ab1, ab12, ab13}
	for _, target := range []string{
		"/api/v1/issues",
		"/api/v1/issues?limit=50",
		"/api/v1/issues?limit=2&offset=0",
		"/api/v1/issues?limit=2&offset=2",
	} {
		want, _ := compareWithMergeBase(t, tracedHandler, trace, mergeBase, generic, target)
		if target == "/api/v1/issues" || target == "/api/v1/issues?limit=50" {
			if !slices.Equal(want.keys, wantOrder) {
				t.Fatalf("%s answered keys %v, want %v (en_US tie-break AB1-1 before AB-2, C-order ranks)", target, want.keys, wantOrder)
			}
		}
	}
}

// attachListCorpusComponents gives the corpus's issues component attachments of each kind the
// listing's component terms resolve (issueComponentsTermsWith), so the comparison covers those
// terms, which seedListCorpus leaves empty: each project a component model of four components,
// and every fifth issue of a project an attachment of its own, which each issue below it in its
// project inherits unless an issue between them has one. The corpus's parents are often of
// another project, where the walk stops. Every tenth issue's attachment is `none` and the others'
// explicit: with one to three of the model's components, but every thirty-fifth with none of
// them, and every fifteenth with a component a re-import retired besides, an `unknown` id. Two of
// the ids, web-ui and webapp, sort one way in byte order and the other way under a collation that
// weighs punctuation last, such as glibc's en_US (CI's and production's), so an array sorted in the
// wrong order shows. It first reads how the corpus's database sorts the pair, and fails, naming the
// server's collation, where webapp does not sort first: there the pair cannot show an array sorted
// in byte order. It vacuums and analyzes the five tables it writes, which seedListCorpus settled
// empty, as settleSpeedCorpus does every table.
func attachListCorpusComponents(t *testing.T, corpus listCorpus) {
	t.Helper()
	var weighsPunctuationLast bool
	var collate, provider string
	if err := corpus.database.Pool.QueryRow(context.Background(), `
		select 'webapp' < 'web-ui', datcollate::text, datlocprovider::text
		from pg_database where datname = current_database()`).Scan(&weighsPunctuationLast, &collate, &provider); err != nil {
		t.Fatalf("read how the corpus's database sorts web-ui and webapp: %v", err)
	}
	if !weighsPunctuationLast {
		t.Fatalf("the corpus's database (datcollate %s, datlocprovider %s) sorts web-ui before webapp, as byte order does, so the pair cannot show an array sorted in byte order", collate, provider)
	}
	t.Logf("the corpus's database (datcollate %s, datlocprovider %s) sorts webapp before web-ui, and byte order the other way", collate, provider)
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			select key, 1, 'acme/' || lower(key), 'main', 1, '{"kind":"system","id":"test"}'::jsonb from projects`,
		`insert into architecture_snapshots (project_key, commit, files) select key, 'c1', '{}'::jsonb from projects`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select s.project_key, c.id, 'Component ' || c.id, '', null, s.id, 1
			from architecture_snapshots s cross join unnest(array['api', 'daemon', 'web-ui', 'webapp']) c(id)`,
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
			where i.number % 15 = 0`,
	} {
		if _, err := corpus.database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("write the corpus's component attachments: %v", err)
		}
	}
	if _, err := corpus.database.Pool.Exec(context.Background(),
		"vacuum (analyze) architecture_sources, architecture_snapshots, components, issue_components, issue_component_members"); err != nil {
		t.Fatalf("vacuum and analyze the corpus's component tables: %v", err)
	}
}

// listAnswer is one listing answer: the bytes the route writes for it, its issues' keys in
// order, and the count of every issue its filters match.
type listAnswer struct {
	body  []byte
	keys  []string
	total int
}

// compareWithMergeBase makes one request of the server, runs the listing statement it sent in
// main's text at 8d354c25 (mainListingText, on mergeBase's connections) and in its own text under
// the generic plan (on generic's), and holds the server's answer and the generic plan's to main's,
// byte for byte. It answers main's answer, and the statement the server sent with its arguments.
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
	want := listStatementAnswer(t, mergeBase, mainListingText(t, listing.sql), listing.arguments, page)
	served := listAnswer{body: response.Body.Bytes()}
	served.keys, served.total = listAnswerKeys(t, served.body, page != nil)
	holdToMergeBase(t, target, "the server's answer", served, want)
	holdToMergeBase(t, target, "the answer of its text under the generic plan", listStatementAnswer(t, generic, listing.sql, listing.arguments, page), want)
	return want, listing
}

// listStatementAnswer runs one listing statement on s's connections, through the scan the route
// reads it with, and encodes the rows as the route writes them: the page it cut beside its count,
// or every row.
func listStatementAnswer(t *testing.T, s *server, statement string, arguments []any, page *issuePage) listAnswer {
	t.Helper()
	var (
		issues []model.IssueSummary
		total  int
		err    error
	)
	if page != nil {
		issues, total, err = s.scanIssuePage(context.Background(), statement, arguments)
	} else {
		issues, err = s.scanIssueSummaries(context.Background(), statement, arguments)
		total = len(issues)
	}
	if err != nil {
		t.Fatalf("run the listing statement: %v", err)
	}
	response := httptest.NewRecorder()
	if page != nil {
		WriteJSON(response, http.StatusOK, page.holding(issues, total))
	} else {
		WriteJSON(response, http.StatusOK, issues)
	}
	answer := listAnswer{body: response.Body.Bytes(), total: total}
	for _, issue := range issues {
		answer.keys = append(answer.keys, issue.Key)
	}
	return answer
}

// listAnswerKeys reads the keys and the count out of an answer the route wrote.
func listAnswerKeys(t *testing.T, body []byte, paged bool) ([]string, int) {
	t.Helper()
	var issues []model.IssueSummary
	total := 0
	if paged {
		var page model.IssueSummaryPage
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
	return keys, total
}

// holdToMergeBase fails the test when got is not want's bytes, naming the issues one answers and
// the other does not, and where the bytes first part.
func holdToMergeBase(t *testing.T, target, what string, got, want listAnswer) {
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
	t.Errorf("%s: %s is not the merge base's bytes: %d issues of %d against %d of %d; missing from it %v, not in the merge base's %v; the bytes part at %d:\n got  %s\n want %s",
		target, what, len(got.keys), got.total, len(want.keys), want.total, missing, extra, at, excerpt(got.body), excerpt(want.body))
}
