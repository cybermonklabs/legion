package api

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func requireBuiltinRanker(t *testing.T, database *store.Store) store.SearchRead {
	t.Helper()
	how, err := database.SearchRead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read how the database ranks: %v", err)
	}
	if !how.Builtin {
		testdb.SkipOutsideCI(t, "the database of DISPATCH_TEST_DATABASE_URL ranks with BM25, and this test needs a server without pg_textsearch")
	}
	return how
}

func builtinReadAnswered(t *testing.T, database *store.Store, parameters searchParameters) searchBM25Read {
	t.Helper()
	ctx := t.Context()
	drainSearchItems(t, ctx, database)
	how := requireBuiltinRanker(t, database)
	parameters.builtin, parameters.missingIndexes = how.Builtin, how.Missing
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the built-in read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the built-in read for %q: %v", parameters.text, err)
	}
	return read
}

func idsListed(read searchBM25Read, list string, kinds ...string) []string {
	var ids []string
	for index, id := range read.ids {
		if read.lists[index] == list && slices.Contains(kinds, read.kinds[index]) {
			ids = append(ids, id)
		}
	}
	return ids
}

func TestTheBuiltinReadOrdersByWordsHeldThenRank(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const query = "server lease epoch"
	issue := func(title, spec string) string {
		t.Helper()
		return createdIssue(t, "file "+title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "RANK", "title": title, "spec": spec, "force": true}, "alice")).Key
	}
	first := createInteractionIssue(t, handler, "RANK", "Filler", "Nothing here.").Key
	repeated := issue("Outage notes", strings.Repeat("The server. ", 30))
	titled := issue("Server notes", "Nothing here.")
	olderTie := issue("Takeover", "A server without its lease.")
	newerTie := issue("Handover", "A server without its lease.")
	bodied := issue("Failover", "The server holds a lease for one epoch.")
	named := issue("Server lease epoch", "Nothing here.")

	search := func(list string, asked ...string) []string {
		t.Helper()
		kinds, _ := parseSearchKinds(asked)
		return idsListed(builtinReadAnswered(t, database, searchParameters{text: query, kinds: kinds, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}), list, asked...)
	}
	if got, want := search(searchListKeyword, "issue"), []string{named, bodied, newerTie, olderTie, titled, repeated}; !slices.Equal(got, want) {
		t.Errorf("the text list orders the issues %v, want %v; %s holds no word", got, want, first)
	}
	if got := search(searchListTitle, "issue"); !slices.Equal(got, []string{named}) {
		t.Errorf("the title list holds the issues %v, want %s alone, whose title holds every word", got, named)
	}

	seedExec(t, database, "a time after every document's for the issue", `update issues set created_at = now() + interval '1 day' where key = $1`, named)
	everyWordInName := createProjectDocument(t, handler, "RANK", "Server lease epoch", "The lease.").ID
	twoInBody := createProjectDocument(t, handler, "RANK", "Notes", "A server and its lease.").ID
	documents := func() []string {
		t.Helper()
		return slices.DeleteFunc(search(searchListKeyword, "document"), func(id string) bool { return id != everyWordInName && id != twoInBody })
	}
	if got, want := documents(), []string{everyWordInName, twoInBody}; !slices.Equal(got, want) {
		t.Errorf("the text list orders the documents %v, want %v: a document counts its name", got, want)
	}
	if got, want := search(searchListTitle, "issue", "document"), []string{everyWordInName, named}; !slices.Equal(got, want) {
		t.Errorf("the title list is %v, want %v: the document holds a word in its body too", got, want)
	}

	for _, row := range []struct {
		name       string
		prefix     string
		others     int
		stripped   bool
		countsName bool
	}{
		{"a vector with room for the name", "lease ", 75_000, false, true},
		{"a vector that still fits the name", "lease ", 87_378, false, true},
		{"the first vector that cannot fit the name", "lease ", 87_379, false, false},
		{"a vector with no room for the name", "lease ", 87_380, false, false},
		{"a vector that fits after merging a shared word", "lease w01 ", 87_378, false, true},
		{"a vector whose UTF-8 bytes leave no room", "lease ééé ", 87_378, false, false},
		{"a vector with stripped filler and a fitting name", "lease ", 149_792, true, true},
		{"a vector with stripped filler and no room for the name", "lease ", 149_793, true, false},
	} {
		seedExec(t, database, row.name, `update search_items set search =
			(select case when $4::bool then to_tsvector('english', $3::text) || array_to_tsvector(array_agg(word))
			             else to_tsvector('english', $3::text || string_agg(word, ' ')) end
			   from (select 'w' || lpad(n::text, 6, '0') as word from generate_series(1, $2::int) n) words)
			where kind = 'document' and id = $1`,
			everyWordInName, row.others, row.prefix, row.stripped)
		want := []string{twoInBody, everyWordInName}
		if row.countsName {
			want = []string{everyWordInName, twoInBody}
		}
		if got := documents(); !slices.Equal(got, want) {
			t.Errorf("%s: the text list orders the documents %v, want %v", row.name, got, want)
		}
	}

	for _, row := range []struct {
		name       string
		vector     string
		others     int
		countsName bool
	}{
		{"a shared word with 256 stored positions", `(select '''leas'':' || string_agg(n::text, ',') from generate_series(1, 256) n)::tsvector || 'w01'::tsvector`, 149_719, true},
		{"a shared word whose positions reach the cap", `'''leas'':16380,16381,16382,16383'::tsvector`, 149_792, true},
		{"a shared word without positions", `'''leas'''::tsvector`, 149_792, true},
		{"mixed stripped words at the string-area limit", `'''aaa'' ''leas'' ''rrrrrrr'''::tsvector`, 149_791, true},
		{"mixed stripped words one byte past the string-area limit", `'''aaa'' ''leas'' ''rrrrrrr'' ''z'''::tsvector`, 149_791, false},
	} {
		seedExec(t, database, row.name, `update search_items set search = (`+row.vector+`) ||
			array_to_tsvector((select array_agg('w' || lpad(n::text, 6, '0')) from generate_series(1, $2::int) n))
			where kind = 'document' and id = $1`, everyWordInName, row.others)
		want := []string{twoInBody, everyWordInName}
		if row.countsName {
			want = []string{everyWordInName, twoInBody}
		}
		if got := documents(); !slices.Equal(got, want) {
			t.Errorf("%s: the text list orders the documents %v, want %v", row.name, got, want)
		}
	}

	t.Run("a fitting boundary vector counts its name over HTTP", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		requireBuiltinRanker(t, database)
		createInteractionIssue(t, handler, "VEDGE", "Filler", "Nothing here.")
		boundary := createProjectDocument(t, handler, "VEDGE", "Xenon", "w000001").ID
		competitor := createProjectDocument(t, handler, "VEDGE", "Notes", "xenon w000001").ID
		awaitBackgroundWrites(t, served)
		drainSearchItems(t, t.Context(), database)
		seedExec(t, database, "a boundary vector that fits the name", `update search_items set search = to_tsvector('english',
			(select string_agg('w' || lpad(n::text, 6, '0'), ' ') from generate_series(1, 87380) n))
			where kind = 'document' and id = $1`, boundary)
		kinds, _ := parseSearchKinds([]string{"document"})
		read := builtinReadAnswered(t, database, searchParameters{text: "xenon w000001", kinds: kinds, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer})
		want := []string{boundary, competitor}
		if got := idsListed(read, searchListKeyword, "document"); !slices.Equal(got, want) {
			t.Errorf("the text list orders the documents %v, want %v: the fitting name counts", got, want)
		}
		answer := searchResponse(t, handler, url.Values{"q": {"xenon w000001"}, "kind": {"document"}, "keywords_only": {"true"}}.Encode())
		var got []string
		for _, hit := range answer.Results {
			got = append(got, hit.ID)
		}
		if !slices.Equal(got, want) || answer.Total != 2 || answer.Reachable != 2 || answer.Degraded != "" {
			t.Errorf("the HTTP search answers %v, total %d, reachable %d, degraded %q; want %v, total 2, reachable 2, not degraded",
				got, answer.Total, answer.Reachable, answer.Degraded, want)
		}
	})

	t.Run("issue placement above its own document works on the built-in path", func(t *testing.T) {
		const word = "zygquxfluxbuiltin"
		embedder := &fakeEmbedder{vectors: map[string][]float32{word: queryVector()}}
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
		requireBuiltinRanker(t, database)
		issueAdded := createInteractionIssue(t, handler, "PLCB", "Pelican roster duties", "Weekly crew notes.")
		uploadSearchDocument(t, handler, issueAdded.Key, "rollout-plan.md", "# Rollout\n\nThe "+word+" rollout schedule for next quarter.\n")
		issueMoved := createSearchIssue(t, handler, "PLCB", "Kestrel mapping effort", "The "+word+" calibration runs for each cycle.")
		uploadSearchDocument(t, handler, issueMoved, word+"-mapping.md", "# Mapping\n\nThe "+word+" calibration runs for each cycle.\n")
		issueAbove := createSearchIssue(t, handler, "PLCB", strings.Repeat(word+" ", 3)+"dashboard", "Status overview.")
		uploadSearchDocument(t, handler, issueAbove, "above-notes.md", "# Notes\n\nThe "+word+" rollout checklist for crews.\n")
		issueAuthor := createSearchIssue(t, handler, "PLCB", "Falcon ledger upkeep", "Routine notes.")
		uploadAs(t, handler, issueAuthor, "bob-plan.md", "# Ledger\n\nThe "+word+" ledger rollout for the north.\n", "bob")
		windowOwedOwners(t, deps)
		processAllPending(t, database, embedder)

		place := func(results []displaymodel.SearchResult, kind, id string) int {
			return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == kind && r.ID == id })
		}
		docOf := func(results []displaymodel.SearchResult, ownerKey string) int {
			return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == ownerKey })
		}

		for _, mode := range []string{"true", "false"} {
			body := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			if mode == "false" && body.Degraded != "" {
				t.Fatalf("setting off, keywords_only=false answered degraded=%q", body.Degraded)
			}
			if added, above := docOf(body.Results, issueAdded.Key), docOf(body.Results, issueAbove); added < 0 || above < 0 {
				t.Fatalf("setting off, keywords_only=%s: the documents of %s and %s stand at %d and %d; want both on the page", mode, issueAdded.Key, issueAbove, added, above)
			}
			if at := place(body.Results, "issue", issueAdded.Key); at >= 0 {
				t.Errorf("setting off, keywords_only=%s added issue %s at %d", mode, issueAdded.Key, at)
			}
			movedAt, specAt := place(body.Results, "issue", issueMoved), docOf(body.Results, issueMoved)
			if movedAt < 0 || movedAt != specAt-1 {
				t.Errorf("setting off, keywords_only=%s: moved issue at %d, spec at %d; want issue directly above spec", mode, movedAt, specAt)
			}
			if aboveAt := place(body.Results, "issue", issueAbove); aboveAt != 0 {
				t.Errorf("setting off, keywords_only=%s: above issue at %d, want 0", mode, aboveAt)
			}
		}

		served.deps.SearchAddedIssues = true
		for _, mode := range []string{"true", "false"} {
			body := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			if mode == "false" && body.Degraded != "" {
				t.Fatalf("setting on, keywords_only=false answered degraded=%q", body.Degraded)
			}
			addedAt, planAt := place(body.Results, "issue", issueAdded.Key), docOf(body.Results, issueAdded.Key)
			if addedAt < 0 || addedAt != planAt-1 {
				t.Errorf("setting on, keywords_only=%s: added issue at %d, plan at %d; want issue directly above plan", mode, addedAt, planAt)
			} else if !strings.Contains(body.Results[addedAt].Snippet, word) || strings.Contains(strings.ToLower(body.Results[addedAt].Snippet), "pelican") {
				t.Errorf("setting on, keywords_only=%s: added issue snippet %q, want plan passage", mode, body.Results[addedAt].Snippet)
			}
		}
		filtered := searchResponse(t, handler, url.Values{"q": {word}, "author": {"bob"}}.Encode())
		if docOf(filtered.Results, issueAuthor) < 0 || place(filtered.Results, "issue", issueAuthor) >= 0 {
			t.Errorf("author=bob: doc at %d, issue at %d; want bob's plan and no added alice issue", docOf(filtered.Results, issueAuthor), place(filtered.Results, "issue", issueAuthor))
		}
		phrased := searchResponse(t, handler, url.Values{"q": {`"` + word + ` rollout"`}}.Encode())
		if docOf(phrased.Results, issueAdded.Key) < 0 || place(phrased.Results, "issue", issueAdded.Key) >= 0 {
			t.Errorf("phrase query: doc at %d, issue at %d; want document match and no added issue", docOf(phrased.Results, issueAdded.Key), place(phrased.Results, "issue", issueAdded.Key))
		}
	})
}

// TestEqualBuiltinHitsStandByKindThenId: hits of one score and one time stand by kind, then id, as
// the BM25 read places them, whatever their ids. So an issue and its spec, which one request writes
// at one time, stand the spec first and the issue just above it (searchIssueAboveItsDocument),
// whatever the spec's random id.
func TestEqualBuiltinHitsStandByKindThenId(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	requireBuiltinRanker(t, database)
	filler := createInteractionIssue(t, handler, "RANK", "Filler", "Nothing here.")
	const id = "00000000-0000-4000-8000-00000000000"
	for _, row := range []struct{ word, comment, ask string }{
		{"zanzibar", id + "1", id + "2"},
		{"quetzal", id + "4", id + "3"},
	} {
		seedExec(t, database, "a comment and an ask of "+row.word+" at one time", `with comment as (
			insert into comments (id, issue_key, author, body, created_at)
			values ($1::uuid, $3, '{"kind":"user","id":"alice"}', $4, '2026-01-01T00:00:00Z'))
			insert into asks (id, issue_key, author, question, created_at)
			values ($2::uuid, $3, '{"kind":"user","id":"alice"}', $4, '2026-01-01T00:00:00Z')`, row.comment, row.ask, filler.Key, row.word)
		drainSearchItems(t, t.Context(), database)
		var got []string
		for _, hit := range searchResponse(t, handler, url.Values{"q": {row.word}, "keywords_only": {"true"}}.Encode()).Results {
			got = append(got, hit.ID)
		}
		if want := []string{row.ask, row.comment}; !slices.Equal(got, want) {
			t.Errorf("%s: a comment and an ask of one rank and one time stand %v, want the ask first, by kind: %v", row.word, got, want)
		}
	}
	issue, spec := "issue "+filler.Key, "document "+filler.PrimaryArtifactID
	var got []string
	ranks := map[string]float64{}
	for _, hit := range searchResponse(t, handler, url.Values{"q": {"the -ferryboat"}, "keywords_only": {"true"}}.Encode()).Results {
		got = append(got, hit.Kind+" "+hit.ID)
		ranks[hit.Kind+" "+hit.ID] = hit.Rank
	}
	if want := []string{issue, spec, "ask " + id + "2", "ask " + id + "3", "comment " + id + "1", "comment " + id + "4"}; !slices.Equal(got, want) {
		t.Errorf("the newest items stand %v, want %v", got, want)
	}
	if above := ranks[issue] - ranks[spec]; math.Abs(above-searchIssueAboveItsDocument) > 1e-12 {
		t.Errorf("%s ranks %g above its spec %s, want %g: the spec stands first in the read, and the issue just above it",
			filler.Key, above, filler.PrimaryArtifactID, searchIssueAboveItsDocument)
	}
}

func TestABuiltinReadPastItsBoundAnswersSearchTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	requireBuiltinRanker(t, database)
	createInteractionIssue(t, handler, "BOUND", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	const query = "q=lighthouse&keywords_only=true"
	if answer := searchResponse(t, handler, query); len(answer.Results) == 0 || answer.Degraded != "" {
		t.Fatalf("the search before the lock answered %+v", answer)
	}
	awaitBackgroundWrites(t, served)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatalf("hold search_items: %v", err)
	}
	endSearchStatementsAt(t, served, 100*time.Millisecond)
	response := searchRequest(t, handler, "q=lighthouse+keeper&keywords_only=true")
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.SearchTimeout.V1Name() {
		t.Fatalf("a search held past its bound answered %d %s, want 503 %s", response.Code, response.Body, apicode.SearchTimeout.V1Name())
	}
	awaitBackgroundWrites(t, served)
	record := oneSearchRecord(t, database, "words = $1", "lighthouse keeper")
	if !slices.ContainsFunc(record.Steps, func(step searchStep) bool {
		return step.Name == searchStepBM25Read && step.Outcome == searchOutcomeTimedOut && step.Path == searchBuiltinPath
	}) {
		t.Errorf("the record's steps %+v hold no %s step that timed out on the path %s", record.Steps, searchStepBM25Read, searchBuiltinPath)
	}
}

func TestAStatusCommentRanksOnItsReadersTextOnTheBuiltinPath(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	requireBuiltinRanker(t, rig.database)
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	older := storeLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)"+strings.Repeat(" moved", 30))
	newer := storeLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `todo` to `done` (`include_children`)")
	rig.makePrivate(t)
	for _, row := range []struct {
		query string
		want  []string
	}{
		{"moved", []string{newer, older}},
		{"moved -triage", []string{newer, older}},
		{"triage", nil},
	} {
		query := keywords(row.query)
		query.Set("kind", "comment")
		response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/search?"+query.Encode(), nil)
		requireTaken(t, "search the status comments", response, http.StatusOK)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		var ids []string
		for _, hit := range answer.Results {
			ids = append(ids, hit.ID)
		}
		if !slices.Equal(ids, row.want) || answer.Total != len(row.want) || answer.Degraded != "" {
			t.Errorf("%q answers %v, total %d, degraded %q; want %v on the text the reader may see", row.query, ids, answer.Total, answer.Degraded, row.want)
		}
	}
	whole := rig.asPerson(t, http.MethodGet, "/api/v1/search?"+url.Values{"q": {"moved"}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode(), nil)
	requireTaken(t, "search the status comments as a reader of every project", whole, http.StatusOK)
	if answer := decodeBody[displaymodel.SearchResponse](t, whole); len(answer.Results) != 2 || answer.Results[0].ID != older {
		t.Errorf("a reader of every project reads %+v, want %s first, whose stored text holds the word 31 times", answer.Results, older)
	}
}

func TestASearchDuringAMoveReadsBuiltinUntilEveryIndexIsBuilt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newSearchIndexWorld(t, "RIDXM")
	seedExec(t, w.database, "the record of the built-in ranking", `insert into search_builtin_ranking default values`)
	var bm25 []store.SearchIndex
	for _, index := range store.SearchIndexes() {
		if strings.Contains(index.Statement, "using bm25") {
			bm25 = append(bm25, index)
			dropSearchIndex(t, w.database, index.Name)
		}
	}
	settle := func(database *store.Store) {
		t.Helper()
		if ranking, err := database.SettleSearchRanking(ctx); err != nil || ranking.Ranker() != store.RankerMoving {
			t.Fatalf("SettleSearchRanking answered ranker %v, %v; want a move", ranking.Ranker(), err)
		}
	}
	settle(w.database)
	requireAnswer := func(world searchIndexWorld, state, mark, path string) {
		t.Helper()
		response := searchRequestOn(t, world.handler, "/api/v1/search", keywords("orrery").Encode())
		answer, id := decodeBody[searchIndexAnswer](t, response), searchIDOf(t, state, response)
		if !answer.has("issue", world.issue) || !answer.has("comment", world.comment) || answer.Degraded != mark {
			t.Errorf("%s: a search answered %+v, degraded %q; want the issue and the comment, degraded %q", state, answer.Results, answer.Degraded, mark)
		}
		awaitBackgroundWrites(t, world.served)
		steps := oneSearchRecord(t, world.database, "id = $1::uuid", id).Steps
		if at := slices.IndexFunc(steps, func(step searchStep) bool { return step.Name == searchStepBM25Read }); at < 0 || steps[at].Path != path {
			t.Errorf("%s: the search's record holds %+v, want its candidate read on the path %s", state, steps, path)
		}
	}
	for _, index := range bm25 {
		requireAnswer(w, "before "+index.Name+" is built", contracts.SearchDegradedIndexesBuilding, searchBuiltinPath)
		buildSearchIndex(t, w.database, index)
		if index.Name == searchBM25KindIndex("ask") {
			second := w
			database := storetest.SecondProcess(t, w.database)
			settle(database)
			at := *w.searchAtCutWorld
			at.handler, at.database, _, at.served = newRegisteredTestServer(t, testServerOptions{store: database})
			second.searchAtCutWorld = &at
			requireAnswer(second, "a second process once "+index.Name+" is built", contracts.SearchDegradedIndexesBuilding, searchBuiltinPath)
		}
	}
	requireAnswer(w, "with every index built", "", searchBM25Wide.String())
	for _, want := range []bool{true, false} {
		if ranking, ended, err := w.database.EndSearchMove(ctx); err != nil || ended != want || ranking.Ranker() != store.RankerBM25 {
			t.Errorf("EndSearchMove answered ranker %v, ended %t, %v; want BM25 and %t", ranking.Ranker(), ended, err, want)
		}
	}
}
