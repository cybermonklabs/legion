package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedharness"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests in this file measure the related-item check on a corpus copied from a
// Dispatch server by scripts/related-recall.sh. They are env-gated so CI never runs them, and they
// set no bound by default: they print what they measured, which is quoted on the pull request.

// recallRecord is one line of the corpus file: an issue (record "issue") or a pair of issues, one
// closed into the other (record "pair"). Times are the server's.
type recallRecord struct {
	Record    string    `json:"record"`
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Status and ClosedAt are the issue as the server holds it now. A done issue is loaded done,
	// so the open-first order the check applies is the order a reader of that server would see,
	// and R1's count, which is of pairs whose target is open, can leave the rest out.
	Status   string     `json:"status"`
	ClosedAt *time.Time `json:"closed_at"`
	Spec     string     `json:"spec"`
	// SpecVersions holds the versions a pair needs besides the latest: a query's first, a
	// target's as of each of its queries' filing.
	SpecVersions []struct {
		Number    int       `json:"number"`
		CreatedAt time.Time `json:"created_at"`
		Markdown  string    `json:"markdown"`
	} `json:"spec_versions"`
	// TitleVersions is a pair's issue's titles over time, present only when it changed.
	TitleVersions []struct {
		CreatedAt time.Time `json:"created_at"`
		Title     string    `json:"title"`
	} `json:"title_versions"`

	// Closed is the done issue whose close reason names Survivor, in Wording ("duplicate of",
	// "folded into" and the rest). Query is the later-filed of the two, searched with as it was
	// filed, and Target the earlier, the issue the check should list: Direction is "forward"
	// when Query is Closed, "reversed" when it is Survivor.
	Closed         string    `json:"closed"`
	Survivor       string    `json:"survivor"`
	Wording        string    `json:"wording"`
	Direction      string    `json:"direction"`
	Query          string    `json:"query"`
	Target         string    `json:"target"`
	QueryCreatedAt time.Time `json:"query_created_at"`
}

type recallCorpus struct {
	project string
	issues  map[string]recallRecord
	pairs   []recallRecord
}

func readRecallCorpus(t *testing.T, path string) recallCorpus {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the recall corpus: %v", err)
	}
	defer file.Close()
	corpus := recallCorpus{issues: map[string]recallRecord{}}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		var record recallRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatalf("decode a recall corpus line: %v", err)
		}
		switch record.Record {
		case "issue":
			corpus.issues[record.Key] = record
			corpus.project = record.Key[:strings.LastIndex(record.Key, "-")]
		case "pair":
			corpus.pairs = append(corpus.pairs, record)
		default:
			t.Fatalf("recall corpus record %q is neither an issue nor a pair", record.Record)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read the recall corpus: %v", err)
	}
	if len(corpus.issues) == 0 {
		t.Fatal("the recall corpus holds no issue")
	}
	return corpus
}

// specAt is the issue's spec as it stood at the given time: the latest copied version created by
// then, or none.
func (corpus recallCorpus) specAt(key string, at time.Time) string {
	spec := ""
	for _, version := range corpus.issues[key].SpecVersions {
		if !version.CreatedAt.After(at) {
			spec = version.Markdown
		}
	}
	return spec
}

// titleAt is the issue's title as it stood at the given time; an issue whose title never changed
// has its title.
func (corpus recallCorpus) titleAt(key string, at time.Time) string {
	issue := corpus.issues[key]
	title := issue.Title
	for index, version := range issue.TitleVersions {
		if index == 0 || !version.CreatedAt.After(at) {
			title = version.Title
		}
	}
	return title
}

// targetStaged is a pair's target as recallStagePair sets it: its title and its spec as they
// stood when the pair's query was filed. The meaning stage's ranking embeds that text for the
// target's row of the set (recallMeaning.targetVectors), so the two read one pair of values.
func (corpus recallCorpus) targetStaged(pair recallRecord) (title, spec string) {
	return corpus.titleAt(pair.Target, pair.QueryCreatedAt), corpus.specAt(pair.Target, pair.QueryCreatedAt)
}

// queryTitle is a pair's query's title at its filing, the part of queryText the check reads
// surfaces from.
func (corpus recallCorpus) queryTitle(pair recallRecord) string {
	return corpus.titleAt(pair.Query, corpus.issues[pair.Query].CreatedAt)
}

// queryText is the text the check reads for a pair's query at its filing: its title and its first
// spec version, as an issue create joins them.
func (corpus recallCorpus) queryText(pair recallRecord) string {
	first := ""
	for _, version := range corpus.issues[pair.Query].SpecVersions {
		if version.Number == 1 {
			first = version.Markdown
		}
	}
	return corpus.queryTitle(pair) + "\n" + first
}

func issueNumber(t *testing.T, key string) int {
	t.Helper()
	number, err := strconv.Atoi(key[strings.LastIndex(key, "-")+1:])
	if err != nil {
		t.Fatalf("issue key %q ends in no number: %v", key, err)
	}
	return number
}

// loadRecallCorpus creates the corpus's project and issues in a fresh database under their own
// keys (a text naming an issue key matches that issue, as on the server it came from), each with
// its latest title and spec and its server's creation and update times, and each done issue
// closed as the server holds it, so a target that is done ranks where a reader would find it.
// DISPATCH_RECALL_LOAD_OPEN=1 loads every issue open instead, as this harness did before the
// close times were copied: that is how a run of it at main loads the same corpus, so the two
// runs compared on the "every pair" line differ in the ranking alone.
// recallStagePair sets a pair's two issues as they stood at its query's filing. Then it
// refreshes the project's term statistics, as the leased pass would have, and answers how long
// that took. options is the test server's: the zero value for the keyword rankings alone, and for
// the meaning stage's ranking the database and the vector set it reads (recallMeaning.register),
// registered before the corpus is written, so every issue reaches the set as a live write does.
func loadRecallCorpus(t *testing.T, corpus recallCorpus, options testServerOptions) (*server, *store.Store, time.Duration) {
	t.Helper()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, options)
	srv := directServer(deps)
	createSuggestionProject(t, handler, corpus.project)

	keys := make([]string, 0, len(corpus.issues))
	for key := range corpus.issues {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return issueNumber(t, a) - issueNumber(t, b) })

	for _, key := range keys {
		issue := corpus.issues[key]
		if _, err := database.Pool.Exec(ctx, `update projects set next_number = $2 where key = $1`,
			corpus.project, issueNumber(t, key)); err != nil {
			t.Fatalf("number %s: %v", key, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": corpus.project, "title": issue.Title, "spec": issue.Spec, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		if created := decodeBody[model.Issue](t, response).Key; created != key {
			t.Fatalf("created %s, want %s", created, key)
		}
		if _, err := database.Pool.Exec(ctx, `update issues set created_at = $2, updated_at = $3 where key = $1`,
			key, issue.CreatedAt, issue.UpdatedAt); err != nil {
			t.Fatalf("date %s: %v", key, err)
		}
		if issue.Status == "done" && os.Getenv("DISPATCH_RECALL_LOAD_OPEN") != "1" {
			closedAt := issue.UpdatedAt
			if issue.ClosedAt != nil {
				closedAt = *issue.ClosedAt
			}
			if _, err := database.Pool.Exec(ctx, `
				update issues set status = 'done', closed_at = $2 where key = $1
			`, key, closedAt); err != nil {
				t.Fatalf("close %s: %v", key, err)
			}
		}
	}

	started := time.Now()
	refresh, err := refreshSearchTermStats(ctx, database.Pool, corpus.project)
	if err != nil {
		t.Fatalf("refresh the term statistics: %v", err)
	}
	refreshed := time.Since(started)
	t.Logf("loaded %d issues (%d searchable items); refresh took %v", len(keys), refresh.Items, refreshed)
	return srv, database, refreshed
}

// recallStaged is what recallStagePair staged for a pair: the target's primary document, the
// spec it now holds (the one its query was filed against) and the spec it held before, which the
// document's windows in a vector set were built from (recallMeaning.stageTargetWindows).
type recallStaged struct {
	document, spec, specBefore string
}

// specChanged reports whether the staged spec says anything the one the document held before it
// does not. The two are compared by their words: a create stores the markdown its own render
// writes, which is the corpus's copy of that version with other whitespace, and windowing a
// document again for whitespace alone would cost a pass and a call of the model and leave the
// same text.
func (staged recallStaged) specChanged() bool {
	return strings.Join(strings.Fields(staged.spec), " ") != strings.Join(strings.Fields(staged.specBefore), " ")
}

// recallStagePair sets the database as it stood when a pair's query was filed, as far as the
// check reads it, and answers what it staged and what puts it back as loadRecallCorpus left it.
// The target takes its title and spec as of that filing, so an issue that is the target of
// several queries filed at different times holds, for each, its text at that query's filing. The
// query is taken out of the search, its issue's and its spec's vectors emptied: it is not a
// competitor of its own text. Every other issue stays as it is now. The term statistics are
// refreshed after, as each pair's picker would have read them over that state.
//
// byEdit says the caller writes the spec of the filing into the document as an edit, which it
// does where a meaning stage ranks and the target's spec changed after that filing
// (recallMeaning.stageTargetWindows): this then writes no spec of its own and restores none,
// since the edit is the write of the document's text, and a version already holding that text
// would leave the settlement no version to write and the index no block to cut. The keyword
// rankings read the same spec either way, through the latest version (document_search,
// issue_embedding_spec), and their term statistics are refreshed again after the edit.
func recallStagePair(t *testing.T, database *store.Store, corpus recallCorpus, pair recallRecord, byEdit bool) (recallStaged, func()) {
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s for %s: %v", what, pair.Query, err)
		}
	}
	var title, artifactID, markdown string
	var number int
	if err := database.Pool.QueryRow(ctx, `
		select i.title, v.artifact_id::text, v.number, v.markdown
		  from issues i
		  join artifacts a on a.issue_key = i.key and a.is_primary
		  join lateral (select artifact_id, number, markdown from artifact_versions
		                 where artifact_id = a.id order by number desc limit 1) v on true
		 where i.key = $1`, pair.Target).Scan(&title, &artifactID, &number, &markdown); err != nil {
		t.Fatalf("read %s's title and spec: %v", pair.Target, err)
	}
	const setTitle = `update issues set title = $2 where key = $1`
	const setSpec = `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`
	stagedTitle, stagedSpec := corpus.targetStaged(pair)
	staged := recallStaged{document: artifactID, spec: stagedSpec, specBefore: markdown}
	editsSpec := byEdit && staged.specChanged()
	exec("set the target's title", setTitle, pair.Target, stagedTitle)
	if !editsSpec {
		exec("set the target's spec", setSpec, artifactID, number, stagedSpec)
	}
	// The search triggers fill a vector only when its title or markdown is written, so an emptied
	// vector stays empty until restore writes them back unchanged.
	exec("empty the query's issue vector", `update issues set search = ''::tsvector where key = $1`, pair.Query)
	exec("empty the query's spec vectors", `
		update artifact_versions v set search = ''::tsvector
		  from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, pair.Query)
	if _, err := refreshSearchTermStats(ctx, database.Pool, corpus.project); err != nil {
		t.Fatalf("refresh the term statistics for %s: %v", pair.Query, err)
	}
	return staged, func() {
		t.Helper()
		exec("restore the target's title", setTitle, pair.Target, title)
		if !editsSpec {
			exec("restore the target's spec", setSpec, artifactID, number, markdown)
		}
		exec("refill the query's issue vector", `update issues set title = title where key = $1`, pair.Query)
		exec("refill the query's spec vectors", `
			update artifact_versions v set markdown = v.markdown
			  from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, pair.Query)
	}
}

// recallOldQuery is the check's query before this rebuild, suggestionQuery as it stood at 08c345f7,
// kept here only to measure the new keyword search against: up to 40 distinct words of the text
// joined with OR for websearch_to_tsquery.
func recallOldQuery(text string) string {
	const wordLimit = 40
	seen := map[string]bool{}
	terms := make([]string, 0, wordLimit)
	for _, word := range strings.Fields(text) {
		word = strings.ToLower(strings.Trim(word, ".,!?;:\"'()[]{}*_`"))
		if word == "" || word == "or" || word == "and" || seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, word)
		if len(terms) >= wordLimit {
			break
		}
	}
	return strings.Join(terms, " OR ")
}

// recallOldSearch runs the old query as the check ran it then (runFusedSearch at 08c345f7), after
// the preparation runSearch makes (prepareSearchOfThePresent): no test server runs a search items
// worker, so the issues loadRecallCorpus writes and the vectors recallStagePair empties reach
// search_items only through that preparation's drain of search_items_queue. It answers nothing for
// a text with no word (recallOldKeywordSearch).
func recallOldSearch(ctx context.Context, srv *server, project, text string) ([]displaymodel.SearchResult, error) {
	if recallOldQuery(text) == "" {
		return nil, nil
	}
	if _, err := srv.prepareSearchOfThePresent(ctx); err != nil {
		return nil, err
	}
	return recallOldKeywordSearch(ctx, srv, project, text)
}

// recallOldKeywordSearch is the old query's search with no preparation: nothing for a text with no
// word or a query of stopwords alone, else search's own keyword search (runKeywordSearch) under
// the normal statement bound. It ranks by BM25 over search_items, which the database measured must
// hold filled, not by the weighted statement runFusedSearch ran.
func recallOldKeywordSearch(ctx context.Context, srv *server, project, text string) ([]displaymodel.SearchResult, error) {
	query := recallOldQuery(text)
	if query == "" {
		return nil, nil
	}
	var nodes int
	if err := srv.deps.Store.Pool.QueryRow(ctx, "select numnode(websearch_to_tsquery('english', $1))", query).Scan(&nodes); err != nil {
		return nil, err
	}
	if nodes == 0 {
		return nil, nil
	}
	response, err := srv.runKeywordSearch(ctx, SearchParameters{Text: query, Project: project, limit: suggestionSearchDepth, Viewer: everyProjectViewer}, searchStatementBound)
	return response.Results, err
}

// recallOldSearch finds an issue the route wrote just before it, first: the write only queues the
// issue's row of search_items, and the old search reads it through the preparation it makes, as
// the search route does. Control: the same keyword search with no preparation
// (recallOldKeywordSearch) does not find the issue, so the row the old search reads is the drain's.
func TestRecallOldSearchReadsWhatTheRouteWroteBeforeIt(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{})
	const text = "Orrery calibration"
	issue := createInteractionIssue(t, handler, "RRECALL", text, "")
	srv := directServer(deps)
	ctx := t.Context()
	undrained, err := recallOldKeywordSearch(ctx, srv, "RRECALL", text)
	if err != nil {
		t.Fatalf("control: the keyword search with no preparation: %v", err)
	}
	if rank := recallRank(undrained, issue.Key); rank != 0 {
		t.Fatalf("control: the keyword search with no preparation ranked %s at %d; want it absent, or the drain decides nothing here", issue.Key, rank)
	}
	results, err := recallOldSearch(ctx, srv, "RRECALL", text)
	if err != nil {
		t.Fatalf("the old search: %v", err)
	}
	if rank := recallRank(results, issue.Key); rank != 1 {
		t.Fatalf("the old search ranked %s at %d of %d; want it first, the only item that holds the words", issue.Key, rank, len(results))
	}
}

// recallPick is the check's term selection (runRelatedCheck's stage 1): the text's rarest words.
func recallPick(ctx context.Context, srv *server, project, text, title, exclude string) (relatedTerms, error) {
	return srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, text, title, relatedExclusion{issueKey: exclude}, probeUnknownTerms)
}

// recallNewSearch runs the check's keyword statement (relatedKeywordQuery) over the picked
// terms, leaving nothing out, since the rank of every item is what is measured; nothing when no
// term was picked.
func recallNewSearch(ctx context.Context, srv *server, project string, picked relatedTerms) ([]displaymodel.SearchResult, error) {
	if picked.NoLexemes || len(picked.Terms) == 0 {
		return nil, nil
	}
	response, err := srv.relatedSearch(ctx, srv.deps.Store.Pool, relatedKeywordStatement, project, everyProjectViewer, picked, nil)
	return response.Results, err
}

// recallRank is the 1-based position of the target's first item (the issue, its spec or anything
// else it owns) among the search's results, before any post-processing, or 0.
func recallRank(results []displaymodel.SearchResult, target string) int {
	for index, result := range results {
		if ownedByIssue(result, target) {
			return index + 1
		}
	}
	return 0
}

// recallItem is one of the check's related items as the harness reports it: the owner it fills
// a place for (an issue's key, or a project document's id) and the kind of item that was
// matched. R1 is about which kinds take the three places, so the kind is recorded beside the
// owner rather than thrown away.
type recallItem struct {
	owner string
	kind  string
}

func (item recallItem) String() string { return item.owner + "(" + item.kind + ")" }

// recallListed is the check's related items for results, in order. Every query's results go
// through the check's own post-processing (fillRelatedItems): the query's own items left out,
// one item per owner, open issues first, then other items on open owners, then everything a
// done issue owns, and the best three of those.
func recallListed(ctx context.Context, srv *server, project, query string, results []displaymodel.SearchResult) []recallItem {
	suggestions := &model.Suggestions{}
	srv.fillRelatedItems(ctx, relatedInput{project: project, source: suggestionSource{kind: "issue", issueKey: query}}, results, suggestions)
	listed := make([]recallItem, 0, len(suggestions.Related))
	for _, item := range suggestions.Related {
		owner := item.Owner.ArtifactID
		if key := suggestedIssueKey(item); key != nil {
			owner = *key
		}
		listed = append(listed, recallItem{owner: owner, kind: item.Kind})
	}
	return listed
}

// The variables of the meaning stage's ranking of TestRelatedRecallOnDuplicates (RC8 of
// dispatch://INFRA-5538, the checks cc-related and cc-floor). With none of them set the test ranks
// by its keyword rankings alone, as on main.
const (
	// recallEmbedderEnv is the set's embedder: one candidate as embed-harness.sh's --candidate
	// gives one (embedharness.ParseCandidate), whose client is the row of its kind in
	// embedharness.ClientKinds and whose size is the set's.
	recallEmbedderEnv = "DISPATCH_RECALL_EMBEDDER_CANDIDATE"
	// recallTextVersionEnv is the set's text version, 1 or 2.
	recallTextVersionEnv = "DISPATCH_RECALL_EMBEDDER_TEXT_VERSION"
	// recallFloorsEnv is one floor, or a comma-separated list of floors, each a ranking.
	recallFloorsEnv = "DISPATCH_RECALL_FLOORS"
	// recallShuffleEnv is a seed: the set's vectors are shuffled among the corpus's items by it
	// before the ranking, cc-related's negative control.
	recallShuffleEnv = "DISPATCH_RECALL_SHUFFLE_VECTORS"
)

// recallMeaning is the meaning stage's ranking a run asks for: the set's embedder, its client and
// its text version, the floors it is ranked at, the shuffle's seed (nil for none), and the set
// once it is registered.
type recallMeaning struct {
	candidate   embedharness.Candidate
	client      embedharness.Client
	textVersion itemblocks.TextVersion
	floors      []float64
	shuffle     *uint64
	sets        *vectorsets.Sets
	set         vectorsets.Set
}

// recallMeaningRanking is the name of the meaning stage's ranking at floor.
func recallMeaningRanking(floor float64) string {
	return "the check's meaning stage at " + strconv.FormatFloat(floor, 'f', -1, 64)
}

// recallMeaningFromEnv reads the meaning stage's ranking from its variables: nil where
// recallEmbedderEnv is unset, which none of the others may be set without.
func recallMeaningFromEnv(t *testing.T) *recallMeaning {
	t.Helper()
	line := os.Getenv(recallEmbedderEnv)
	if line == "" {
		for _, name := range []string{recallTextVersionEnv, recallFloorsEnv, recallShuffleEnv} {
			if os.Getenv(name) != "" {
				t.Fatalf("%s is set, and %s is not: the meaning stage's ranking needs its set's embedder", name, recallEmbedderEnv)
			}
		}
		return nil
	}
	meaning := &recallMeaning{}
	var err error
	if meaning.candidate, err = embedharness.ParseCandidate(line); err != nil {
		t.Fatalf("%s: %v", recallEmbedderEnv, err)
	}
	signIn, err := embedharness.SignInFromEnvironment(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if meaning.client, err = embedharness.NewClient(meaning.candidate, signIn); err != nil {
		t.Fatal(err)
	}
	version, err := strconv.Atoi(os.Getenv(recallTextVersionEnv))
	if err == nil {
		meaning.textVersion, err = itemblocks.TextVersionOf(version)
	}
	if err != nil {
		t.Fatalf("%s=%q: expected the set's text version, 1 or 2", recallTextVersionEnv, os.Getenv(recallTextVersionEnv))
	}
	for _, value := range strings.Split(os.Getenv(recallFloorsEnv), ",") {
		// A floor that is not a number is refused here, NaN among them: ParseFloat reads "NaN",
		// and neither the bounds nor the list of floors already read says no to it, so a run
		// would embed the corpus and rank at a floor nothing can score above.
		floor, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil || math.IsNaN(floor) || floor < 0 || floor > 1.01 || slices.Contains(meaning.floors, floor) {
			t.Fatalf("%s=%q: expected one floor or a comma-separated list of floors, each from 0 to 1.01, once", recallFloorsEnv, os.Getenv(recallFloorsEnv))
		}
		meaning.floors = append(meaning.floors, floor)
	}
	if value := os.Getenv(recallShuffleEnv); value != "" {
		seed, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: expected a seed, a whole number", recallShuffleEnv, value)
		}
		meaning.shuffle = &seed
	}
	return meaning
}

// register registers the set on a database of its own as a process registers its current
// embedder (vectorsets.Register), the embeddings store's set at text version 1 and 1,536
// dimensions and a set of the new store otherwise, and answers the test server's options over
// them. The key holds no client: the related-item check each create of the corpus runs then
// searches by keywords alone and calls no model service, and each ranking reads the set with the
// query vectors of its own (recallMeaning.rank), at its own floor.
func (m *recallMeaning) register(t *testing.T) testServerOptions {
	t.Helper()
	database := storetest.Open(t)
	sets, err := vectorsets.Register(context.Background(), database, vectorsets.Setup{Current: &vectorsets.Key{
		Identity: m.client.Identity(), TextVersion: m.textVersion, Dimension: m.candidate.Size, Floor: m.floors[0],
	}})
	if err != nil {
		t.Fatalf("register the set of %s: %v", m.client.Identity(), err)
	}
	m.sets, m.set = sets, *sets.State().Current
	return testServerOptions{store: database, vectorSets: sets}
}

// recallWindowTicks bounds the block-index ticks that window the corpus (reconcileUntilIdle): far
// past what any project's corpus takes, so a tick that never runs out of work fails the test
// rather than hang it.
const recallWindowTicks = 100000

// recallEmbedWait bounds the wait for the set's queue to embed the corpus: far past what a copy
// of a project's issues takes, so a queue that never finishes - a model service that refuses
// every call - fails the test rather than hold it to the test binary's own timeout.
const recallEmbedWait = 2 * time.Hour

// recallEmbedBatches bounds the batches one staged document's windows take to embed
// (recallMeaning.embedPending): far past the batches a document of any corpus makes, so a queue
// that embeds nothing and reports no block fails the test rather than spin.
const recallEmbedBatches = 10000

// recallSetRows is the table of the set's rows and the condition that keeps them to the set.
func (m *recallMeaning) recallSetRows() (table, where string) {
	if m.set.Store == vectorsets.SetRowsStore {
		return "public.embedding_set_rows", " and set_id = " + strconv.FormatInt(m.set.ID, 10)
	}
	return "public.embeddings", ""
}

// counts is the set's rows with something to embed, those of them that lack a vector of their
// current text, and those that failed for good (dead).
func (m *recallMeaning) counts(t *testing.T, database *store.Store) (items, lacking, failed int) {
	t.Helper()
	table, where := m.recallSetRows()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*),
		       count(*) filter (where not dead and (embedding is null or embedded_hash is distinct from content_hash)),
		       count(*) filter (where dead)
		from `+table+` where text_snapshot ~ '[^[:space:]]'`+where).Scan(&items, &lacking, &failed); err != nil {
		t.Fatalf("count the rows of %s: %v", m.set, err)
	}
	return items, lacking, failed
}

// recallDocsService is the test server's document service, which windows the corpus.
func recallDocsService(t *testing.T, srv *server) *docs.Service {
	t.Helper()
	service, ok := srv.deps.Docs.(*docs.Service)
	if !ok {
		t.Fatal("the test server holds no document service to run the block-index tick with")
	}
	return service
}

// queueDeps is the set's queue as a server paces it: what embedCorpus runs and what one staged
// document's windows are embedded through (embedPending).
func (m *recallMeaning) queueDeps(database *store.Store) embedqueue.Deps {
	return embedqueue.Deps{Store: database, Embedder: m.client, Set: m.set, Sets: m.sets}.Paced()
}

// embedCorpus windows and embeds the corpus once into the set, as a server does: the backfill
// marks every owner for a set of the new store (vectorsets.MarkOwners), the block-index tick
// windows every owner owed until a tick finds nothing to do (reconcileUntilIdle), and the set's
// queue (embedqueue.Run, paced as a server paces it) embeds until no row lacks a vector, on three
// reads in a row, and at most for recallEmbedWait. It then builds the set's indexes
// (vectorsets.BuildIndexes), so the meaning arms read the set as production's do, and shuffles
// its vectors where the run asks for it.
func (m *recallMeaning) embedCorpus(t *testing.T, srv *server, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	started := time.Now()
	if err := vectorsets.MarkOwners(ctx, database); err != nil {
		t.Fatalf("mark the corpus's owners for %s: %v", m.set, err)
	}
	service := recallDocsService(t, srv)
	reconcileUntilIdle(t, service, recallWindowTicks)
	windowed := time.Since(started)

	deps := m.queueDeps(database)
	run, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		embedqueue.Run(run, deps)
	}()
	// The queue's goroutine holds connections of the pool: a t.Fatalf in the loop below would
	// leave it running while the test's database is taken down. Both this cleanup and the stop
	// below end it, and either may run first: a cancelled context is cancelled again for
	// nothing, and a closed channel is received from at once.
	testcleanup.Add(t, func() {
		stop()
		<-stopped
	})
	reported, deadline := time.Now(), time.Now().Add(recallEmbedWait)
	var items, lacking, failed int
	for whole := 0; whole < 3; {
		time.Sleep(time.Second)
		items, lacking, failed = m.counts(t, database)
		if items > 0 && lacking == 0 {
			whole++
		} else {
			whole = 0
		}
		if time.Since(reported) > time.Minute {
			t.Logf("embedding the corpus into %s: %d of %d rows lack a vector, %d failed", m.set, lacking, items, failed)
			reported = time.Now()
		}
		if time.Now().After(deadline) {
			t.Fatalf("the corpus was not embedded into %s within %s: %d of its %d rows lack a vector, %d failed",
				m.set, recallEmbedWait, lacking, items, failed)
		}
	}
	stop()
	<-stopped
	if err := vectorsets.BuildIndexes(ctx, database); err != nil {
		t.Fatalf("build the indexes of %s: %v", m.set, err)
	}
	t.Logf("the corpus is in %s: %d rows, %d failed; windowed in %s, embedded and indexed in %s",
		m.set, items, failed, windowed.Round(time.Millisecond), (time.Since(started) - windowed).Round(time.Millisecond))
	if m.shuffle != nil {
		m.shuffleVectors(t, database)
	}
}

// shuffleVectors gives each of the set's rows that holds a vector the vector of another row, by
// a permutation the seed draws, in one statement, which reads every vector as it stood before it:
// cc-related's negative control, a ranking that cannot find the target by meaning.
func (m *recallMeaning) shuffleVectors(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	table, where := m.recallSetRows()
	rows, err := database.Pool.Query(ctx, `select kind, id from `+table+` where embedding is not null`+where+` order by kind, id`)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", m.set, err)
	}
	var kinds, ids []string
	var kind, id string
	for rows.Next() {
		if err := rows.Scan(&kind, &id); err != nil {
			t.Fatalf("read the rows of %s: %v", m.set, err)
		}
		kinds, ids = append(kinds, kind), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of %s: %v", m.set, err)
	}
	permutation := rand.New(rand.NewPCG(*m.shuffle, *m.shuffle^0x9e3779b97f4a7c15)).Perm(len(ids))
	fromKinds, fromIDs := make([]string, len(ids)), make([]string, len(ids))
	for index, from := range permutation {
		fromKinds[index], fromIDs[index] = kinds[from], ids[from]
	}
	setOf := func(alias string) string { return strings.ReplaceAll(where, "set_id", alias+".set_id") }
	tag, err := database.Pool.Exec(ctx, `
		update `+table+` e set embedding = s.embedding
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as p (kind, id, from_kind, from_id)
		join `+table+` s on s.kind = p.from_kind and s.id = p.from_id`+setOf("s")+`
		where e.kind = p.kind and e.id = p.id`+setOf("e"), kinds, ids, fromKinds, fromIDs)
	if err != nil {
		t.Fatalf("shuffle the vectors of %s: %v", m.set, err)
	}
	t.Logf("shuffled the %d vectors of %s among the corpus's items by the seed %d", tag.RowsAffected(), m.set, *m.shuffle)
}

// recallQueryVectors answers each query of the corpus with the vector its set's client gave it
// before the ranking (recallMeaning.queryVectors), under the client's identity: the meaning stage
// embeds a query at each floor, and the client is called once a query, outside the stage's 3 s
// bound, so no ranking falls back on a slow call.
type recallQueryVectors struct {
	client  embedharness.Client
	vectors map[string][]float32
}

func (v recallQueryVectors) Identity() string     { return v.client.Identity() }
func (v recallQueryVectors) Limits() embed.Limits { return v.client.Limits() }

func (v recallQueryVectors) Embed(_ context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType != embed.InputQuery || len(texts) != 1 {
		return nil, errors.New("the recall ranking embeds one query at a time")
	}
	vector, ok := v.vectors[texts[0]]
	if !ok {
		return nil, errors.New("a query the recall ranking did not embed before it ranked")
	}
	return [][]float32{vector}, nil
}

// queryVectors embeds each pair's query text once through the set's client, with its retries
// (embedharness.EmbedTexts), and answers the embedder the rankings read them from.
func (m *recallMeaning) queryVectors(t *testing.T, corpus recallCorpus) embed.Embedder {
	t.Helper()
	var texts []string
	for _, pair := range corpus.pairs {
		if text := corpus.queryText(pair); !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	vectors, err := embedharness.EmbedTexts(context.Background(), m.client, m.candidate.Size, texts, embed.InputQuery,
		embedharness.NewPace(m.client.Limits()), 4)
	if err != nil {
		t.Fatalf("embed the corpus's queries through %s: %v", m.client.Identity(), err)
	}
	answers := recallQueryVectors{client: m.client, vectors: make(map[string][]float32, len(texts))}
	for index, text := range texts {
		answers.vectors[text] = vectors[index]
	}
	return answers
}

// targetVectors is the vector each pair's target holds in the set while that pair is ranked: its
// text as of the query's filing, embedded through the set's client with its retries
// (embedharness.EmbedTexts), once for each distinct text, by the corpus's order of pairs.
//
// The corpus is embedded once, before any pair is staged (embedCorpus), and staging a pair
// re-embeds nothing: a write of artifact_versions.markdown enqueues the issue's text on an
// insert of a version alone, the title's write enqueues a text the queue no longer reads, and
// the queue has stopped. The row's vector would therefore be of the target's latest text, which
// a query filed before that text was written would be scored against; the ranking stages this
// vector in its place (stageTargetVector).
//
// The text is the one embedding_set_enqueue_issue writes for the target's row under the staged
// title and spec (corpus.targetStaged): embedding_issue_text at the set's text version, main's
// at 1.
//
// It answers nothing for a run that shuffles the set's vectors (recallShuffleEnv): that run's
// rows deliberately hold another item's vector, and giving the target the vector of its own
// text would be the one row the negative control could still be found by.
func (m *recallMeaning) targetVectors(t *testing.T, database *store.Store, corpus recallCorpus) [][]float32 {
	t.Helper()
	if m.shuffle != nil {
		return nil
	}
	ctx := context.Background()
	var texts []string
	at := make([]int, len(corpus.pairs))
	for index, pair := range corpus.pairs {
		title, spec := corpus.targetStaged(pair)
		var text string
		if err := database.Pool.QueryRow(ctx, `select public.embedding_issue_text($1::smallint, $2, $3, $4)`,
			m.textVersion.Number(), pair.Target, title, spec).Scan(&text); err != nil {
			t.Fatalf("build %s's text as of the filing of %s: %v", pair.Target, pair.Query, err)
		}
		if at[index] = slices.Index(texts, text); at[index] < 0 {
			at[index] = len(texts)
			texts = append(texts, text)
		}
	}
	vectors, err := embedharness.EmbedTexts(ctx, m.client, m.candidate.Size, texts, embed.InputDocument,
		embedharness.NewPace(m.client.Limits()), 4)
	if err != nil {
		t.Fatalf("embed the corpus's targets as of their queries' filing through %s: %v", m.client.Identity(), err)
	}
	answers := make([][]float32, len(corpus.pairs))
	for index, text := range at {
		answers[index] = vectors[text]
	}
	return answers
}

// stageTargetVector gives the target's issue row in the set the vector of the text the pair
// stages (targetVectors) and answers the write that puts the row's own vector back. The vector
// alone is written: a meaning arm reads the vector and the set's predicate, and the row's text
// snapshot, which the staged title's write has already moved, reaches no ranking.
func (m *recallMeaning) stageTargetVector(t *testing.T, database *store.Store, pair recallRecord, vector []float32) (restore func()) {
	t.Helper()
	ctx := context.Background()
	table, where := m.recallSetRows()
	read := `select embedding::text from ` + table + ` where kind = 'issue' and id = $1` + where
	write := `update ` + table + ` set embedding = $2::vector where kind = 'issue' and id = $1` + where
	var kept *string
	if err := database.Pool.QueryRow(ctx, read, pair.Target).Scan(&kept); err != nil {
		t.Fatalf("read %s's vector in %s: %v", pair.Target, m.set, err)
	}
	set := func(what string, value any) {
		t.Helper()
		tag, err := database.Pool.Exec(ctx, write, pair.Target, value)
		if err != nil {
			t.Fatalf("%s %s's vector in %s: %v", what, pair.Target, m.set, err)
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("%s %s's vector in %s wrote %d rows, want one", what, pair.Target, m.set, tag.RowsAffected())
		}
	}
	set("stage", embed.Literal(vector))
	return func() { set("restore", kept) }
}

// recallWindowRow is one window row of the set: the text it holds, which the meaning arms rank
// the document's passages by.
type recallWindowRow struct{ text string }

// recallEditor is who the staging's edits are written by: the person whose issues the corpus is
// loaded as (loadRecallCorpus writes them as alice).
var recallEditor = model.Actor{Kind: "user", ID: "alice"}

// documentWindows is every window row of document's blocks in the set, by its id: the rows the
// meaning arms rank the document's passages from (`<artifact id>#<block>`, refs' window write).
func (m *recallMeaning) documentWindows(t *testing.T, database *store.Store, document string) map[string]recallWindowRow {
	t.Helper()
	table, where := m.recallSetRows()
	rows, err := database.Pool.Query(context.Background(), `
		select id, text_snapshot from `+table+`
		 where kind = $1 and split_part(id, '#', 1) = $2`+where, refs.DocumentWindowKind, document)
	if err != nil {
		t.Fatalf("read the windows of %s in %s: %v", document, m.set, err)
	}
	defer rows.Close()
	windows := map[string]recallWindowRow{}
	for rows.Next() {
		var id string
		var window recallWindowRow
		if err := rows.Scan(&id, &window.text); err != nil {
			t.Fatalf("read a window of %s in %s: %v", document, m.set, err)
		}
		windows[id] = window
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s in %s: %v", document, m.set, err)
	}
	return windows
}

// recallWindowTexts is the texts of windows, sorted: what two states of a document's windows are
// compared by, since the ids of its windows are its blocks', which an edit mints again.
func recallWindowTexts(windows map[string]recallWindowRow) []string {
	texts := make([]string, 0, len(windows))
	for _, window := range windows {
		texts = append(texts, window.text)
	}
	slices.Sort(texts)
	return texts
}

// embedPending embeds every row of the set that lacks a vector of its current text, batch after
// batch, through the queue's own pass (embedqueue.ProcessBatch) rather than the loop embedCorpus
// runs: one edited document's windows are a handful of rows, and a pass that reads them embeds
// them with no wait of its own.
func (m *recallMeaning) embedPending(t *testing.T, database *store.Store) {
	t.Helper()
	deps := m.queueDeps(database)
	for batch := 0; ; batch++ {
		if batch == recallEmbedBatches {
			t.Fatalf("%d batches of the queue of %s still had rows lacking a vector", batch, m.set)
		}
		succeeded, failed, blocked, _, err := embedqueue.ProcessBatch(context.Background(), deps)
		if err != nil {
			t.Fatalf("embed the rows of %s that lack a vector: %v", m.set, err)
		}
		if succeeded+failed == 0 || blocked {
			return
		}
	}
}

// latestSpecVersion is the number of the document's latest version holding markdown, the version
// document_search, the issue's text and the block index all read it at.
func latestSpecVersion(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1::uuid and markdown is not null`,
		document).Scan(&number); err != nil {
		t.Fatalf("read the latest version of %s: %v", document, err)
	}
	return number
}

// openForEdit takes issue out of its done state while its document is edited, and answers what
// puts the state back: a closed issue settles nothing (docs' settlement), so the edit of its
// document would never take the version the index reads it at. The state is back before any
// ranking reads it, and an open issue is left alone.
func openForEdit(t *testing.T, database *store.Store, issue string) (close func()) {
	t.Helper()
	ctx := context.Background()
	var status string
	var closedAt *time.Time
	if err := database.Pool.QueryRow(ctx, `select status, closed_at from issues where key = $1`, issue).Scan(&status, &closedAt); err != nil {
		t.Fatalf("read the state of %s: %v", issue, err)
	}
	if status != "done" {
		return func() {}
	}
	if _, err := database.Pool.Exec(ctx, `update issues set status = 'open', closed_at = null where key = $1`, issue); err != nil {
		t.Fatalf("open %s for the edit of its spec: %v", issue, err)
	}
	return func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update issues set status = $2, closed_at = $3 where key = $1`, issue, status, closedAt); err != nil {
			t.Fatalf("close %s again after the edit of its spec: %v", issue, err)
		}
	}
}

// editSpec writes markdown into the issue's document as an editor does - through the document
// service the test server runs (replaceDocumentText, the one way a document write runs) - waits
// for the settlement that writes the next version, has the block index cut that version's
// blocks and windows (reconcileUntilIdle) and embeds them (embedPending), in every set the
// document is owed windows in, and refreshes the project's term statistics, as every other
// staging of a pair leaves them refreshed (recallStagePair). It answers the markdown the
// version holds, the live text the room settled, which may differ from markdown in its
// whitespace, as the create's own version does.
//
// An edit leaves what a document write leaves. A pair the staging touches ends with two more
// versions of its target's spec than the corpus loaded, one holding the spec of the query's
// filing and one holding the spec it had before; the index mints the block ids of each version,
// so the ids of the document's windows are other ids than before the pair, and each row of them
// carries the moment it was written and embedded at. The texts are what the check reads, and
// they are what the restore is held to (stageTargetWindows). Nothing of the check reads an
// issue's version history either: document_search, issue_embedding_spec and the block index
// read the latest version alone.
func (m *recallMeaning) editSpec(t *testing.T, service *docs.Service, database *store.Store, project, issue, document, markdown string) string {
	t.Helper()
	before := latestSpecVersion(t, database, document)
	closeAgain := openForEdit(t, database, issue)
	if _, err := replaceDocumentText(database, service, document, markdown, recallEditor); err != nil {
		t.Fatalf("write the spec of %s: %v", issue, err)
	}
	written := testwait.UntilPolling(t, 5*time.Millisecond,
		fmt.Sprintf("the edit of %s's spec to settle into a version past %d", issue, before),
		func() (string, bool) {
			var number int
			var settled string
			if err := database.Pool.QueryRow(context.Background(), `
				select number, markdown from artifact_versions
				 where artifact_id = $1::uuid and markdown is not null order by number desc limit 1`,
				document).Scan(&number, &settled); err != nil {
				t.Fatalf("read the settled spec of %s: %v", issue, err)
			}
			return settled, number > before
		})
	closeAgain()
	reconcileUntilIdle(t, service, recallWindowTicks)
	m.embedPending(t, database)
	if _, err := refreshSearchTermStats(context.Background(), database.Pool, project); err != nil {
		t.Fatalf("refresh the term statistics after the edit of %s's spec: %v", issue, err)
	}
	return written
}

// stageTargetWindows writes the spec as it stood at the query's filing into the target's primary
// document as an edit, so the live text, the index and the windows of the set hold it and the
// check's meaning stage ranks the document's passages as they stood then. Without it they would
// be the windows of the spec the corpus loaded - its latest - which the filer never saw, and a
// target the check listed by one of them would be counted for text written after its query
// (RC8, the architect's decision of 2026-12-01,
// dispatch://INFRA-5538/comment/30f65ae9-1324-4098-959e-cf02523c4c58). Windowing the staged
// markdown without the edit is what that decision turns down: the index accounts for no block of
// a text no version holds, so those windows would hold their context alone, which at text
// version 2 nearly repeats the issue's own vector and at text version 1 holds almost nothing, so
// the two sets would err by different amounts and RC8's comparison would lean toward the head.
//
// The keyword half reads the spec of the filing as it read it before: the edit writes a version
// holding that spec as the room settles it, the same words, which is what document_search and
// the issue's text read, and the term statistics are refreshed over that state (editSpec). For
// the pairs this does not stage - a run with no meaning stage, and a pair whose spec did not
// change (recallStaged.specChanged) - recallStagePair writes the spec as it always has.
//
// What it answers puts the document back: the spec it held before the pair, written the same
// way, cut and embedded again, and held to the texts its windows had.
func (m *recallMeaning) stageTargetWindows(t *testing.T, service *docs.Service, database *store.Store, project string, pair recallRecord, staged recallStaged) (restore func()) {
	t.Helper()
	kept := m.documentWindows(t, database, staged.document)
	settled := m.editSpec(t, service, database, project, pair.Target, staged.document, staged.spec)
	windows := m.requireStagedWindows(t, database, staged.document, settled, staged.specBefore)
	t.Logf("%s: the spec of %s as of that filing is written as an edit and windowed: %d windows in %s, %d before",
		pair.Query, pair.Target, len(windows), m.set, len(kept))
	return func() {
		m.editSpec(t, service, database, project, pair.Target, staged.document, staged.specBefore)
		after := m.documentWindows(t, database, staged.document)
		if got, want := recallWindowTexts(after), recallWindowTexts(kept); !slices.Equal(got, want) {
			t.Fatalf("%s holds %d windows in %s after the staging of %s, want the %d texts it held before:\ngot  %q\nwant %q",
				staged.document, len(after), m.set, pair.Query, len(kept), got, want)
		}
		m.requireWindowsEmbedded(t, database, staged.document, len(after))
	}
}

// requireStagedWindows answers the document's windows in the set, and fails the test unless they
// are the staged spec's and are embedded: every word of the spec the edit settled stands in one
// of them, and no word the spec before it held and that one does not. The words are compared
// whole (strings.Fields of each text), so a word of the staged spec is no cover for the longer
// word of the spec before it that holds it, and each word is whole in some window wherever a
// window boundary falls, since every piece of a long block repeats the characters before its cut
// (itemblocks.WindowOverlapChars) and a block's text is the markdown itself (refs'
// documentBlockTexts).
func (m *recallMeaning) requireStagedWindows(t *testing.T, database *store.Store, document, settled, held string) map[string]recallWindowRow {
	t.Helper()
	windows := m.documentWindows(t, database, document)
	words := func(from string, into map[string]bool) map[string]bool {
		if into == nil {
			into = map[string]bool{}
		}
		for _, word := range strings.Fields(from) {
			into[word] = true
		}
		return into
	}
	staged := words(settled, nil)
	var windowed map[string]bool
	for _, window := range windows {
		windowed = words(window.text, windowed)
	}
	var missing, left []string
	for word := range staged {
		if !windowed[word] {
			missing = append(missing, word)
		}
	}
	for word := range words(held, nil) {
		if !staged[word] && windowed[word] {
			left = append(left, word)
		}
	}
	slices.Sort(missing)
	slices.Sort(left)
	if len(missing) > 0 || len(left) > 0 {
		shown := make([]string, 0, len(windows))
		for id, window := range windows {
			shown = append(shown, id+": "+text.HeadRunes(window.text, 200))
		}
		slices.Sort(shown)
		t.Fatalf("the windows of %s in %s hold none of %d words of the spec as of the filing (%q and the rest) and %d words of the spec it held before (%q and the rest), so the check would rank by other text than the query's filer saw. Its windows are:\n\t%s",
			document, m.set, len(missing), firstWord(missing), len(left), firstWord(left), strings.Join(shown, "\n\t"))
	}
	m.requireWindowsEmbedded(t, database, document, len(windows))
	return windows
}

// firstWord is the first of words, or "" where there are none: what a fault names.
func firstWord(words []string) string {
	if len(words) == 0 {
		return ""
	}
	return words[0]
}

// requireWindowsEmbedded fails the test unless every window of document in the set carries a
// vector of its own text, which a meaning arm reads it by.
func (m *recallMeaning) requireWindowsEmbedded(t *testing.T, database *store.Store, document string, windows int) {
	t.Helper()
	table, where := m.recallSetRows()
	var lacking int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from `+table+`
		 where kind = $1 and split_part(id, '#', 1) = $2 and text_snapshot ~ '[^[:space:]]'
		   and (embedding is null or embedded_hash is distinct from content_hash)`+where,
		refs.DocumentWindowKind, document).Scan(&lacking); err != nil {
		t.Fatalf("count the windows of %s in %s that lack a vector: %v", document, m.set, err)
	}
	if lacking > 0 {
		t.Fatalf("%d of the %d windows of %s in %s lack a vector of their text", lacking, windows, document, m.set)
	}
}

// rank is the check's meaning stage for a pair's query at floor (relatedMeaningStage): the text's
// vector, the meaning query over the terms stage 1 picked, the set read at floor, and the query's
// own issue left out as the check leaves out the issue it is filed for. A text the picker found
// no word in is a check that is not made, and ranks nothing.
func (m *recallMeaning) rank(t *testing.T, srv *server, vectors embed.Embedder, project, query, text string, picked relatedTerms, floor float64) []displaymodel.SearchResult {
	t.Helper()
	if picked.NoLexemes {
		return nil
	}
	pick := &relatedPick{ready: make(chan struct{}), terms: picked}
	close(pick.ready)
	input := relatedInput{project: project, text: text, source: suggestionSource{kind: "issue", issueKey: query}}
	read := vectorsets.Snapshot{Set: m.set, Embedder: vectors, Floor: floor}
	stage := srv.relatedMeaningStage(context.Background(), nil, read, project, text, everyProjectViewer, pick, input.excluded())
	if stage.reason != "" {
		t.Fatalf("the check's meaning stage for %s at the floor %v did not answer: %s", query, floor, stage.reason)
	}
	return stage.response.Results
}

// logCounts gives RC8's two counts at each floor, open (the pairs whose target is open) and every
// (every pair), beside the pairs the staging touched (touched, those whose target's spec changed
// after the filing, which are staged by an edit of that spec), one line a floor that a floor
// fit's table reads (embed-harness.sh fit-floor).
func (m *recallMeaning) logCounts(t *testing.T, open, every []int, openOf, everyOf, touched int) {
	t.Helper()
	for index, floor := range m.floors {
		line, err := json.Marshal(map[string]any{
			"floor": floor, "open_pairs": open[index], "open_of": openOf, "every_pairs": every[index], "every_of": everyOf,
			"touched_pairs": touched,
			"identity":      m.client.Identity(), "text_version": m.textVersion.Number(), "size": m.candidate.Size, "shuffled": m.shuffle != nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("the meaning stage's counts: %s", line)
	}
}

// TestRelatedRecallOnDuplicates measures the check's recall of duplicates: for each pair of issues one was
// closed into ("Duplicate of", "Folded into" and the other wordings related-recall.sh reads),
// does the related-item check list the earlier-filed issue (the target), searching with the
// later-filed one's text as it was filed (the query) against every other issue of its project?
// The query is the closed issue (forward) or, when the issue it was closed into was filed later,
// that issue (reversed). It runs the old 40-word OR query and the check's keyword query under
// ranked among each search's results, which kind of item took each of the three places, and
// whether it was listed, then each query's count per wording and over every pair.
//
// The counts are of the pairs whose target is open, which is the population R1 is about: a
// target already done is one the check deliberately ranks below every open item, so counting it
// would measure the rule the check applies against the rule it does not. Every pair is still
// replayed and printed; the pairs with a done target are counted apart.
// DISPATCH_RECALL_REQUIRE_NO_LOSS=1 fails it if the check lists fewer targets than the old query.
//
// With DISPATCH_RECALL_EMBEDDER_CANDIDATE, DISPATCH_RECALL_EMBEDDER_TEXT_VERSION and
// DISPATCH_RECALL_FLOORS (recallMeaningFromEnv) it ranks a third way, the check's meaning stage
// (relatedMeaningStage, then fillRelatedItems), at each floor of the list: the corpus is loaded
// into a database whose set is that embedder's, at that text version and size, windowed and
// embedded once (recallMeaning.embedCorpus), and each floor ranks from those vectors, with the
// target's own vectors those of its text as of the query's filing: its issue row's, from the
// text the pair stages (recallMeaning.targetVectors, stageTargetVector), and, where the
// target's spec changed after that filing, the spec of the moment written into its document as
// an edit, cut into blocks and windows by the index and embedded (stageTargetWindows), which
// leaves that document two versions more than the corpus loaded. It gives RC8's open-pair and
// every-pair counts at each floor, with the number of pairs the staging touched
// (recallMeaning.logCounts). DISPATCH_RECALL_SHUFFLE_VECTORS=<seed> shuffles the set's vectors
// among the corpus's items first, cc-related's negative control.
func TestRelatedRecallOnDuplicates(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DISPATCH_RECALL_CORPUS")
	if path == "" {
		t.Skip("DISPATCH_RECALL_CORPUS must name a file scripts/related-recall.sh wrote")
	}
	corpus := readRecallCorpus(t, path)
	if len(corpus.pairs) == 0 {
		t.Fatal("the recall corpus holds no pair")
	}
	meaning := recallMeaningFromEnv(t)
	var options testServerOptions
	if meaning != nil {
		options = meaning.register(t)
	}
	srv, database, _ := loadRecallCorpus(t, corpus, options)
	ctx := context.Background()
	var queryVectors embed.Embedder
	var targetVectors [][]float32
	var service *docs.Service
	if meaning != nil {
		meaning.embedCorpus(t, srv, database)
		queryVectors = meaning.queryVectors(t, corpus)
		targetVectors = meaning.targetVectors(t, database, corpus)
		service = recallDocsService(t, srv)
	}

	rankings := []string{"old 40-word OR query", "the check's keyword query"}
	// The meaning stage's rankings follow the keyword ones, one for each floor of the run.
	keywordRankings := len(rankings)
	if meaning != nil {
		for _, floor := range meaning.floors {
			rankings = append(rankings, recallMeaningRanking(floor))
		}
	}
	// listed[wording][ranking] counts the pairs whose target that ranking's search listed, over
	// the pairs R1 counts (the target open); pairs counts each wording's such pairs. everyPair
	// counts the same over every pair whatever its target's status, which is the number a run of
	// this harness at main answers, where every corpus issue is loaded open: the two runs are
	// compared on that line and on no other.
	listed := map[string][]int{}
	pairs := map[string]int{}
	everyPair := make([]int, len(rankings))
	// done counts the replayed pairs R1 leaves out: those whose target is already closed, and
	// touched the pairs whose target's spec changed after the filing, which the staging writes
	// as an edit of that spec (stageTargetWindows).
	done, touched := 0, 0
	for pairIndex, pair := range corpus.pairs {
		staged, restoreText := recallStagePair(t, database, corpus, pair, targetVectors != nil)
		restores := []func(){restoreText}
		if targetVectors != nil {
			// The target holds, while this pair is ranked, the vectors of its text as of the
			// query's filing: its issue row's, and, where its spec changed after that filing,
			// its spec written as an edit and its windows cut and embedded from it. A shuffled
			// run keeps the vectors the shuffle gave the rows (targetVectors).
			restores = append(restores, meaning.stageTargetVector(t, database, pair, targetVectors[pairIndex]))
			if staged.specChanged() {
				touched++
				restores = append(restores, meaning.stageTargetWindows(t, service, database, corpus.project, pair, staged))
			}
		}
		// Each stage is undone in the order the pair put it on, last first.
		restore := func() {
			for at := len(restores) - 1; at >= 0; at-- {
				restores[at]()
			}
		}
		text := corpus.queryText(pair)
		picked, err := recallPick(ctx, srv, corpus.project, text, corpus.queryTitle(pair), pair.Query)
		if err != nil {
			t.Fatalf("pick terms for %s: %v", pair.Query, err)
		}
		searches := make([][]displaymodel.SearchResult, len(rankings))
		if searches[0], err = recallOldSearch(ctx, srv, corpus.project, text); err != nil {
			t.Fatalf("old query for %s: %v", pair.Query, err)
		}
		if searches[1], err = recallNewSearch(ctx, srv, corpus.project, picked); err != nil {
			t.Fatalf("the check's keyword query for %s: %v", pair.Query, err)
		}
		if meaning != nil {
			for index, floor := range meaning.floors {
				searches[keywordRankings+index] = meaning.rank(t, srv, queryVectors, corpus.project, pair.Query, text, picked, floor)
			}
		}
		counted := corpus.issues[pair.Target].Status != "done"
		if !counted {
			done++
		}
		if counted {
			if listed[pair.Wording] == nil {
				listed[pair.Wording] = make([]int, len(rankings))
			}
			pairs[pair.Wording]++
		}
		var report, listedAt []string
		for index, results := range searches {
			rank := "absent"
			if position := recallRank(results, pair.Target); position > 0 {
				rank = fmt.Sprintf("%d of %d", position, len(results))
			}
			items := recallListed(ctx, srv, corpus.project, pair.Query, results)
			shown := "not listed"
			position := slices.IndexFunc(items, func(item recallItem) bool { return item.owner == pair.Target })
			if position >= 0 {
				shown = fmt.Sprintf("listed %d of %d", position+1, len(items))
				everyPair[index]++
				if counted {
					listed[pair.Wording][index]++
				}
			}
			// A run of many floors gives each pair's meaning rankings as the floors that list
			// the target, so a line holds one pair whatever the floors.
			if index >= keywordRankings && len(meaning.floors) > 1 {
				if position >= 0 {
					listedAt = append(listedAt, strconv.FormatFloat(meaning.floors[index-keywordRankings], 'f', -1, 64))
				}
				continue
			}
			report = append(report, fmt.Sprintf("%s: ranked %s, %s %v", rankings[index], rank, shown, items))
		}
		if meaning != nil && len(meaning.floors) > 1 {
			report = append(report, fmt.Sprintf("the check's meaning stage: listed at %d of %d floors [%s]",
				len(listedAt), len(meaning.floors), strings.Join(listedAt, " ")))
		}
		restore()
		t.Logf("%s %q %s, %s: query %s, target %s [%s]%s (%d terms): %s",
			pair.Closed, pair.Wording, pair.Survivor, pair.Direction, pair.Query, pair.Target,
			corpus.issues[pair.Target].Status, map[bool]string{false: " not counted"}[counted],
			len(picked.Terms), strings.Join(report, "; "))
	}

	wordings := make([]string, 0, len(pairs))
	for wording := range pairs {
		wordings = append(wordings, wording)
	}
	slices.Sort(wordings)
	total := make([]int, len(rankings))
	for _, wording := range wordings {
		for index := range rankings {
			total[index] += listed[wording][index]
		}
	}
	totals := func(group string, counts []int, of int) {
		parts := make([]string, len(rankings))
		for index, name := range rankings {
			parts[index] = fmt.Sprintf("%s %d of %d", name, counts[index], of)
		}
		t.Logf("target among the three related items, %s: %s", group, strings.Join(parts, ", "))
	}
	for _, wording := range wordings {
		totals(fmt.Sprintf("%q", wording), listed[wording], pairs[wording])
	}
	counted := len(corpus.pairs) - done
	totals("every pair whose target is open", total, counted)
	totals("every pair, as a run at main counts them", everyPair, len(corpus.pairs))
	t.Logf("pairs replayed: %d; counted (target open): %d; left out (target done): %d; touched by the staging (the target's spec changed after the filing): %d",
		len(corpus.pairs), counted, done, touched)
	if meaning != nil {
		meaning.logCounts(t, total[keywordRankings:], everyPair[keywordRankings:], counted, len(corpus.pairs), touched)
	}
	if os.Getenv("DISPATCH_RECALL_REQUIRE_NO_LOSS") == "1" && total[1] < total[0] {
		t.Fatalf("the check's ranking lists %d targets, the old query %d", total[1], total[0])
	}
}

// TestRelatedCheckLatencyOnRecallCorpus times the check's stage 1 (term pick and keyword query)
// on the recall corpus, loaded as TestRelatedRecallOnDuplicates loads it, for one issue's own
// text (DISPATCH_RECALL_LATENCY_ISSUE names it) and for a 10,000-word spec built from the
// corpus's words: p50, p95 and max over 20 runs each, after one untimed run. It also times five
// more refreshes of the project's term statistics.
func TestRelatedCheckLatencyOnRecallCorpus(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DISPATCH_RECALL_CORPUS")
	if path == "" {
		t.Skip("DISPATCH_RECALL_CORPUS must name a file scripts/related-recall.sh wrote")
	}
	timed := os.Getenv("DISPATCH_RECALL_LATENCY_ISSUE")
	if timed == "" {
		t.Skip("DISPATCH_RECALL_LATENCY_ISSUE must name the corpus issue whose text is timed")
	}
	corpus := readRecallCorpus(t, path)
	issue, ok := corpus.issues[timed]
	if !ok {
		t.Fatalf("the recall corpus holds no issue %s", timed)
	}
	srv, database, refreshed := loadRecallCorpus(t, corpus, testServerOptions{})
	ctx := context.Background()

	refreshes := []time.Duration{refreshed}
	for range 5 {
		started := time.Now()
		if _, err := refreshSearchTermStats(ctx, database.Pool, corpus.project); err != nil {
			t.Fatalf("refresh the term statistics: %v", err)
		}
		refreshes = append(refreshes, time.Since(started))
	}
	t.Logf("refresh of %s's term statistics: %v", corpus.project, refreshes)

	// The corpus's words in the order they first appear, repeated until there are 10,000.
	var vocabulary []string
	seen := map[string]bool{}
	keys := make([]string, 0, len(corpus.issues))
	for key := range corpus.issues {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return issueNumber(t, a) - issueNumber(t, b) })
	for _, key := range keys {
		for _, word := range strings.Fields(corpus.issues[key].Title + " " + corpus.issues[key].Spec) {
			if !seen[word] {
				seen[word] = true
				vocabulary = append(vocabulary, word)
			}
		}
	}
	var long strings.Builder
	for index := range 10000 {
		switch {
		case index == 0:
		case index%20 == 0:
			long.WriteString("\n")
		default:
			long.WriteString(" ")
		}
		long.WriteString(vocabulary[index%len(vocabulary)])
	}

	// The long spec's title is its first line, as a filer's title is the first thing they write.
	title, _, _ := strings.Cut(long.String(), "\n")
	for _, run := range []struct {
		name, text, title, exclude string
	}{
		{timed + "'s title and spec", issue.Title + "\n" + issue.Spec, issue.Title, timed},
		{"a 10,000-word spec", long.String(), title, corpus.project + "-0"},
	} {
		stageOne := func() ([]displaymodel.SearchResult, relatedTerms, error) {
			picked, err := recallPick(ctx, srv, corpus.project, run.text, run.title, run.exclude)
			if err != nil {
				return nil, picked, err
			}
			results, err := recallNewSearch(ctx, srv, corpus.project, picked)
			return results, picked, err
		}
		results, picked, err := stageOne()
		if err != nil {
			t.Fatalf("stage 1 for %s: %v", run.name, err)
		}
		const rounds = 20
		latencies := make([]time.Duration, 0, rounds)
		for range rounds {
			started := time.Now()
			if _, _, err := stageOne(); err != nil {
				t.Fatalf("stage 1 for %s: %v", run.name, err)
			}
			latencies = append(latencies, time.Since(started))
		}
		slices.Sort(latencies)
		t.Logf("stage 1 for %s (%d words, %d terms, %d results) over %d runs: p50=%v p95=%v max=%v",
			run.name, len(strings.Fields(run.text)), len(picked.Terms), len(results), rounds,
			latencies[(rounds-1)/2], latencies[(rounds*95+99)/100-1], latencies[rounds-1])
	}
}
