package api

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
	// digest is the SHA-256 of the corpus file, which a kept load records (recallLoaded).
	digest string
}

func readRecallCorpus(t *testing.T, path string) recallCorpus {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the recall corpus: %v", err)
	}
	defer file.Close()
	corpus := recallCorpus{issues: map[string]recallRecord{}}
	hash := sha256.New()
	scanner := bufio.NewScanner(io.TeeReader(file, hash))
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
	corpus.digest = hex.EncodeToString(hash.Sum(nil))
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
func loadRecallCorpus(t *testing.T, corpus recallCorpus) (*server, *store.Store) {
	t.Helper()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	srv := directServer(deps)
	createSuggestionProject(t, handler, corpus.project)

	keys := make([]string, 0, len(corpus.issues))
	for key := range corpus.issues {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return issueNumber(t, a) - issueNumber(t, b) })

	rawSpecs := 0
	for _, key := range keys {
		issue := corpus.issues[key]
		if _, err := database.Pool.Exec(ctx, `update projects set next_number = $2 where key = $1`,
			corpus.project, issueNumber(t, key)); err != nil {
			t.Fatalf("number %s: %v", key, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": corpus.project, "title": issue.Title, "spec": issue.Spec, "force": true,
		}, "alice")
		rawSpec := false
		if response.Code == http.StatusBadRequest {
			// A spec whose blocks point at rows the corpus does not hold (an ask block's reading,
			// a pointer into another document) is refused by the create; its text goes in as the
			// primary document's markdown, which the search triggers read.
			rawSpec = true
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": corpus.project, "title": issue.Title, "force": true,
			}, "alice")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		if rawSpec {
			rawSpecs++
			if _, err := database.Pool.Exec(ctx, `
				update artifact_versions v set markdown = $2
				  from artifacts a
				 where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary
				   and v.number = (select max(number) from artifact_versions where artifact_id = a.id)`, key, issue.Spec); err != nil {
				t.Fatalf("write %s's spec: %v", key, err)
			}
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
	// Work a create leaves running after its response can write the issue's updated_at after the
	// loop dated it, so the dates are written again once that work is done.
	awaitQuietDatabase(t, database, true)
	createdAt := make([]time.Time, len(keys))
	updatedAt := make([]time.Time, len(keys))
	for index, key := range keys {
		createdAt[index], updatedAt[index] = corpus.issues[key].CreatedAt, corpus.issues[key].UpdatedAt
	}
	if _, err := database.Pool.Exec(ctx, `
		update issues i set created_at = d.created_at, updated_at = d.updated_at
		  from unnest($1::text[], $2::timestamptz[], $3::timestamptz[]) d(key, created_at, updated_at)
		 where i.key = d.key`, keys, createdAt, updatedAt); err != nil {
		t.Fatalf("date the issues again: %v", err)
	}
	t.Logf("loaded %d issues, %d of them with a spec the create refused, written as markdown", len(keys), rawSpecs)
	return srv, database
}

// recallCensus is what a load of the corpus holds: the corpus file it read, its row counts and
// digests of every issue, version and search row. A copy of a kept load must hold the same.
type recallCensus struct {
	Corpus      string `json:"corpus"`
	Issues      int    `json:"issues"`
	Versions    int    `json:"versions"`
	SearchItems int    `json:"search_items"`
	Queued      int    `json:"queued"`
	Text        string `json:"text"`
	SearchRows  string `json:"search_rows"`
}

func recallCensusOf(t *testing.T, database *store.Store, corpus string) recallCensus {
	t.Helper()
	census := recallCensus{Corpus: corpus, Text: recallTextDigest(t, database)}
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from issues), (select count(*) from artifact_versions),
		       (select count(*) from search_items), (select count(*) from search_items_queue),
		       (select md5(coalesce(string_agg(kind || ':' || id || ':' || search::text, '|' order by kind, id), '')) from search_items)`).Scan(
		&census.Issues, &census.Versions, &census.SearchItems, &census.Queued, &census.SearchRows); err != nil {
		t.Fatalf("read the census of the loaded corpus: %v", err)
	}
	return census
}

// recallSettle drains the search items queue as the first search would, then analyzes the
// database. A test database copies storetest's template, which turns autovacuum off for
// search_items (searchItemsStatistics), so a load holds that table with no statistics, which no
// production table lacks, and the planner prices each search of it without them.
func recallSettle(t *testing.T, srv *server, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := srv.drainSearchItemsBeforeSearch(ctx); err != nil {
		t.Fatalf("drain the search items queue of the load: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the load: %v", err)
	}
}

// recallLoaded answers the loaded corpus, settled (recallSettle): loadRecallCorpus's load, or,
// where DISPATCH_RECALL_TEMPLATE names a database on the test server, a copy of a load kept under
// that name, so a run at a later head skips the hours a load takes. A run that finds no such
// database loads and settles the corpus, records the load's census in it (recall_load.census) and
// keeps it under that name; every run then works on its own copy, which keeps the load's
// statistics. The copy's census, read before anything writes to it, must equal the load's, the
// corpus file included; then this tree's migrations and search indexes go onto it.
func recallLoaded(t *testing.T, corpus recallCorpus) (*server, *store.Store) {
	t.Helper()
	kept := os.Getenv("DISPATCH_RECALL_TEMPLATE")
	if kept == "" {
		srv, database := loadRecallCorpus(t, corpus)
		recallSettle(t, srv, database)
		return srv, database
	}
	ctx := context.Background()
	adminURL := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if adminURL == "" {
		t.Fatal("DISPATCH_RECALL_TEMPLATE needs DISPATCH_TEST_DATABASE_URL, the server that holds it")
	}
	adminURL = testdb.WithConnectDeadline(t, adminURL)
	server, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("the admin URL of the Postgres server does not parse")
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test server on %s: %v", server.Host, err)
	}
	defer admin.Close(ctx)
	// The two corpus tests run in parallel: the first to take this session lock loads and keeps
	// the corpus, and the other waits for it and copies it.
	if _, err := admin.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, "dispatch-recall-template:"+kept); err != nil {
		t.Fatalf("lock %s on %s: %v", kept, server.Host, err)
	}
	var exists bool
	if err := admin.QueryRow(ctx, `select exists (select from pg_database where datname = $1)`, kept).Scan(&exists); err != nil {
		t.Fatalf("look for %s on %s: %v", kept, server.Host, err)
	}
	if !exists {
		recallKeepLoad(t, admin, corpus, kept)
	}

	name, err := testdb.NewDatabaseName("dispatch_recall")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+" template "+pgx.Identifier{kept}.Sanitize()+" strategy file_copy"); err != nil {
		t.Fatalf("copy %s on %s: %v", kept, server.Host, err)
	}
	testcleanup.Add(t, func() {
		dropCtx, cancel := testdb.DropContext(t)
		defer cancel()
		drop, err := pgx.Connect(dropCtx, adminURL)
		if err != nil {
			t.Errorf("connect to drop %s: %v", name, err)
			return
		}
		defer drop.Close(dropCtx)
		if err := testdb.Drop(dropCtx, drop, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off in %s: %v", name, err)
	}
	database, err := store.Open(ctx, testdb.DatabaseURL(*server, name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the recall copy's pool to come back, so the pool closes", database.Pool.Close)
	})
	var recorded []byte
	if err := database.Pool.QueryRow(ctx, `select census from recall_load.census`).Scan(&recorded); err != nil {
		t.Fatalf("read the census the load of %s recorded: %v", kept, err)
	}
	var load recallCensus
	if err := json.Unmarshal(recorded, &load); err != nil {
		t.Fatalf("decode the census the load of %s recorded: %v", kept, err)
	}
	if copied := recallCensusOf(t, database, corpus.digest); copied != load {
		t.Fatalf("the copy of %s holds %+v, want the load's %+v", kept, copied, load)
	}
	t.Logf("copied the kept load %s: %+v", kept, load)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes of %s: %v", name, err)
	}
	_, _, deps := newTestServer(t, testServerOptions{store: database})
	return directServer(deps), database
}

// recallKeepLoad loads and settles the corpus (recallSettle), records the load's census in it
// and keeps it on admin's server as kept. Postgres copies only a database no session is connected
// to, so the load's own sessions are ended first, and its server is not used again.
func recallKeepLoad(t *testing.T, admin *pgx.Conn, corpus recallCorpus, kept string) {
	t.Helper()
	ctx := context.Background()
	started := time.Now()
	srv, database := loadRecallCorpus(t, corpus)
	recallSettle(t, srv, database)
	census := recallCensusOf(t, database, corpus.digest)
	recorded, err := json.Marshal(census)
	if err != nil {
		t.Fatalf("encode the load's census: %v", err)
	}
	for _, statement := range []string{`create schema recall_load`, `create table recall_load.census (census jsonb not null)`} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the load's census table (%s): %v", statement, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into recall_load.census values ($1)`, recorded); err != nil {
		t.Fatalf("record the load's census: %v", err)
	}
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the load's database name: %v", err)
	}
	keep := "create database " + pgx.Identifier{kept}.Sanitize() + " template " + pgx.Identifier{name}.Sanitize() + " strategy file_copy"
	testwait.Until(t, "the copy of the load as "+kept, func() (string, bool) {
		if _, err := admin.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity where datname = $1`, name); err != nil {
			t.Fatalf("end the load's sessions: %v", err)
		}
		if _, err := admin.Exec(ctx, keep); err != nil {
			return err.Error(), false
		}
		return "", true
	})
	t.Logf("kept the load as %s in %s: %+v", kept, time.Since(started).Round(time.Second), census)
}

// recallStagePair sets the database as it stood when a pair's query was filed, as far as the
// check reads it, and answers what puts it back as loadRecallCorpus left it. The target takes its
// title and spec as of that filing, so an issue that is the target of several queries filed at
// different times holds, for each, its text at that query's filing. The query's issue and spec
// vectors are emptied, which search_items copies on its next drain: the check's match reads those
// vectors and finds none of the query's items. search_items keeps the query's text, which the old
// query's BM25 read ranks, so the query's own items still reach that read's answer, and
// recallListed leaves them out. Every other issue stays as it is now.
func recallStagePair(t *testing.T, database *store.Store, corpus recallCorpus, pair recallRecord) (restore func()) {
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s for %s: %v", what, pair.Query, err)
		}
	}
	var title, artifactID, markdown, targetSearch, querySearch string
	var number int
	var updatedAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		select i.title, v.artifact_id::text, v.number, v.markdown, i.updated_at, i.search::text
		  from issues i
		  join artifacts a on a.issue_key = i.key and a.is_primary
		  join lateral (select artifact_id, number, markdown from artifact_versions
		                 where artifact_id = a.id order by number desc limit 1) v on true
		 where i.key = $1`, pair.Target).Scan(&title, &artifactID, &number, &markdown, &updatedAt, &targetSearch); err != nil {
		t.Fatalf("read %s's title and spec: %v", pair.Target, err)
	}
	if err := database.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, pair.Query).Scan(&querySearch); err != nil {
		t.Fatalf("read %s's issue vector: %v", pair.Query, err)
	}
	const setTitle = `update issues set title = $2, updated_at = $3 where key = $1`
	const setSpec = `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`
	restore = func() {
		t.Helper()
		exec("restore the target's spec", setSpec, artifactID, number, markdown)
		exec("restore the target's title", setTitle, pair.Target, title, updatedAt)
		// The title write rebuilt the vector from the restored spec, but an issue whose spec
		// loadRecallCorpus wrote after its create held its title's words alone.
		exec("restore the target's issue vector", `update issues set search = $2::tsvector where key = $1`, pair.Target, targetSearch)
		exec("refill the query's spec vectors", `
			update artifact_versions v set markdown = v.markdown
			  from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, pair.Query)
		exec("restore the query's issue vector", `update issues set search = $2::tsvector where key = $1`, pair.Query, querySearch)
	}
	staged := false
	defer func() {
		if !staged {
			restore()
		}
	}()
	// Only an insert of a document version refreshes its issue's vector, so write the title last.
	exec("set the target's spec", setSpec, artifactID, number, corpus.specAt(pair.Target, pair.QueryCreatedAt))
	exec("set the target's title", setTitle, pair.Target, corpus.titleAt(pair.Target, pair.QueryCreatedAt), updatedAt)
	// The search triggers fill a vector only when its title or markdown is written, so an emptied
	// vector stays empty until restore writes them back unchanged.
	exec("empty the query's issue vector", `update issues set search = ''::tsvector where key = $1`, pair.Query)
	exec("empty the query's spec vectors", `
		update artifact_versions v set search = ''::tsvector
		  from artifacts a where a.id = v.artifact_id and a.issue_key = $1 and a.is_primary`, pair.Query)
	staged = true
	return restore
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
// hold filled, not by the weighted statement runFusedSearch ran. It runs past every route, so its
// context is given the viewer its transaction reads (snapshotViewerOf), as its parameters name it.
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
	response, err := srv.runKeywordSearch(withHeldViewer(ctx, everyProjectViewer), searchParameters{text: query, project: project, limit: suggestionSearchDepth, viewer: everyProjectViewer}, searchStatementBound)
	return response.Results, err
}

// recallOldSearch finds an issue the route wrote just before it, first: where the search items
// worker has not taken the write, its issue's row of search_items is only queued, and the old
// search reads it through the preparation it makes, as the search route does. The create's own
// near-copy gate and related-item check drain the queue on a server that runs no worker, so the
// test puts the issue back as such a server's worker would find it: its row gone and the issue
// queued. Control: the same keyword search with no preparation (recallOldKeywordSearch) does not
// find the issue, so the row the old search reads is the drain's.
func TestRecallOldSearchReadsWhatTheRouteWroteBeforeIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	const text = "Orrery calibration"
	issue := createInteractionIssue(t, handler, "RRECALL", text, "")
	seedExec(t, database, "the issue's row of search_items, untaken", `
		with gone as (delete from search_items where kind = 'issue' and id = $1 returning id)
		insert into search_items_queue (kind, item_id) values ('issue', $1)`, issue.Key)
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

// recallOrderWorld loads, as loadRecallCorpus does, a pair's query and two targets whose spec at
// the query's filing held another word than it holds now: RORDER-1, created with its spec, and
// RORDER-3, whose spec is written after its create as loadRecallCorpus writes a spec the create
// refused, so its issue vector holds its title alone.
func recallOrderWorld(t *testing.T) (*store.Store, recallCorpus, []recallRecord) {
	t.Helper()
	at := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	filed := at.Add(time.Minute)
	historical := func(markdown string) []struct {
		Number    int       `json:"number"`
		CreatedAt time.Time `json:"created_at"`
		Markdown  string    `json:"markdown"`
	} {
		return []struct {
			Number    int       `json:"number"`
			CreatedAt time.Time `json:"created_at"`
			Markdown  string    `json:"markdown"`
		}{{Number: 1, CreatedAt: at, Markdown: markdown}}
	}
	corpus := recallCorpus{project: "RORDER", issues: map[string]recallRecord{
		"RORDER-1": {Key: "RORDER-1", Title: "Target", Spec: "modernquartz", CreatedAt: at, UpdatedAt: at.Add(time.Hour),
			SpecVersions: historical("archaiccedar")},
		"RORDER-2": {Key: "RORDER-2", Title: "Query", Spec: "querysextant", CreatedAt: filed, UpdatedAt: filed},
		"RORDER-3": {Key: "RORDER-3", Title: "Refused", CreatedAt: at, UpdatedAt: at.Add(2 * time.Hour),
			SpecVersions: historical("archaicfern")},
	}}
	_, database := loadRecallCorpus(t, corpus)
	seedExec(t, database, "RORDER-3's spec, as a refused create's", `
		update artifact_versions v set markdown = 'rawbasalt'
		  from artifacts a
		 where a.id = v.artifact_id and a.issue_key = 'RORDER-3' and a.is_primary
		   and v.number = (select max(number) from artifact_versions where artifact_id = a.id)`)
	return database, corpus, []recallRecord{
		{Query: "RORDER-2", Target: "RORDER-1", QueryCreatedAt: filed},
		{Query: "RORDER-2", Target: "RORDER-3", QueryCreatedAt: filed},
	}
}

// requireRecallTarget fails t unless key's spec is markdown and its issue vector matches holds
// (when it names a word) and not lacks.
func requireRecallTarget(t *testing.T, database *store.Store, key, markdown, holds, lacks string) {
	t.Helper()
	var stored string
	var held, lacked, documentVector bool
	if err := database.Pool.QueryRow(t.Context(), `
		select v.markdown, i.search @@ plainto_tsquery('english', $2), i.search @@ plainto_tsquery('english', $3),
		       v.search = search_vector('', search_document_text(v.markdown)) and d.search = v.search
		  from issues i
		  join artifacts a on a.issue_key = i.key and a.is_primary
		  join artifact_versions v on v.artifact_id = a.id
		  join document_search d on d.artifact_id = a.id and d.number = v.number
		 where i.key = $1`, key, holds, lacks).Scan(&stored, &held, &lacked, &documentVector); err != nil {
		t.Fatalf("read %s's spec and issue vector: %v", key, err)
	}
	if strings.TrimSpace(stored) != markdown || (holds != "" && !held) || lacked || !documentVector {
		t.Fatalf("%s: spec is %q (want %q), issue vector holds %q: %t, holds %q: %t, document vectors correct: %t",
			key, strings.TrimSpace(stored), markdown, holds, held, lacks, lacked, documentVector)
	}
}

// recallTextDigest is a digest of every issue, version and document_search row, vectors included.
func recallTextDigest(t *testing.T, database *store.Store) string {
	t.Helper()
	var digest string
	if err := database.Pool.QueryRow(t.Context(), `select md5(
		(select string_agg(to_jsonb(i)::text, '' order by i.key) from issues i) ||
		(select string_agg(to_jsonb(v)::text, '' order by v.artifact_id, v.number) from artifact_versions v) ||
		(select string_agg(to_jsonb(d)::text, '' order by d.artifact_id) from document_search d))`).Scan(&digest); err != nil {
		t.Fatalf("digest the corpus's issues and documents: %v", err)
	}
	return digest
}

// recallStagePair gives the target its spec at the query's filing and an issue vector of that
// spec, and its restore puts back every column of every issue and version, the vectors included,
// also the title-only vector of an issue whose spec was written after its create. Only an insert
// of a version rebuilds its issue's vector, so a stage that writes the title before the spec
// leaves the current spec's words in the target's vector, and a restore that does leaves the
// words of the spec at the query's filing there.
func TestRecallStagePairStagesAndRestoresTheTargetsText(t *testing.T) {
	t.Parallel()
	database, corpus, pairs := recallOrderWorld(t)
	requireRecallTarget(t, database, "RORDER-3", "rawbasalt", "", "rawbasalt")
	before := recallTextDigest(t, database)
	restore := recallStagePair(t, database, corpus, pairs[0])
	requireRecallTarget(t, database, "RORDER-1", "archaiccedar", "archaiccedar", "modernquartz")
	restore()
	requireRecallTarget(t, database, "RORDER-1", "modernquartz", "modernquartz", "archaiccedar")
	restore = recallStagePair(t, database, corpus, pairs[1])
	requireRecallTarget(t, database, "RORDER-3", "archaicfern", "archaicfern", "rawbasalt")
	restore()
	if after := recallTextDigest(t, database); after != before {
		t.Fatalf("restored issues and documents digest to %s, want %s as loaded", after, before)
	}
}

// recallPick is the check's term selection (runRelatedCheck's stage 1): the text's rarest words,
// read after the drain of search_items_queue the check makes first on a server that runs no
// search items worker, so the pick and the keyword statement after it (recallNewSearch) read
// every write committed before them.
func recallPick(ctx context.Context, srv *server, project, text, title, exclude string) (relatedTerms, error) {
	if err := srv.drainSearchItemsBeforeSearch(ctx); err != nil {
		return relatedTerms{}, err
	}
	return srv.pickRelatedTerms(ctx, srv.deps.Store.Pool, project, text, title, relatedExclusion{issueKey: exclude}, model.Actor{}, everyProjectViewer, dropUnheldTerms)
}

// recallNewSearch runs the check's stage 1 reads over the picked terms (relatedKeywordSearch): the
// match of the terms and the keyword statement over its rows, leaving nothing out, since the rank
// of every item is what is measured; nothing when no term was picked. It runs past every route, so
// its context is given the viewer its transaction reads (snapshotViewerOf), held for no credential.
func recallNewSearch(ctx context.Context, srv *server, project string, picked relatedTerms) ([]displaymodel.SearchResult, error) {
	if picked.NoLexemes || len(picked.Terms) == 0 {
		return nil, nil
	}
	response, err := srv.relatedKeywordSearch(withHeldViewer(ctx, everyProjectViewer), project, picked, nil, false, func(relatedMatches, error) {})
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
	suggestions := &displaymodel.Suggestions{}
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

// recallMainMatchesQuery is main's ranking of the check's matches, as the test's own statement, so
// that neither a change of the head's ranking nor this issue's merge into main moves it: each row
// of the project's search_items that holds a chosen lexeme, ranked by the sum of the idf of the
// chosen lexemes it holds plus 0.001 × ts_rank_cd of its vector against the chosen lexemes'
// tsquery (normalization 32), kept by the tests the head's match makes of each row
// (relatedKeywordMatches). It binds relatedMatchArguments' six parameters; rows of equal rank are
// ordered as the head's are, by updated_at, then id (searchQueryBody).
var recallMainMatchesQuery = `
with q as (select $1::tsquery as tsq, $6::jsonb as viewer),
term_weights as materialized (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.at from unnest($3::text[], $4::float8[]) with ordinality w(lexeme, idf, at)
),
keyword_matches as (
  select s.kind, s.id, s.written_at, s.c as r
    from (select s.kind, s.id, s.written_at, s.node_kind, s.node_id,
                 sum(w.idf order by w.at) + 0.001 * ts_rank_cd(s.search, (select tsq from q), 32) as c
            from term_weights w
            join search_items s on s.search @@ w.tq
           where s.project_key = $2
           group by s.kind, s.id, s.written_at, s.node_kind, s.node_id, s.search
          offset 0) s, q
   where ` + searchBM25OwnerFilter(searchOneProject, searchViewer) + `
     and ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, searchParam(relatedMatchesSeen)) + `
)
select kind, id, written_at, r from keyword_matches`

// recallMainSearch is the check's keyword search for picked with main's ranking of its matches
// (recallMainMatchesQuery) in place of the head's, the rest of the check as the head runs it.
func recallMainSearch(ctx context.Context, srv *server, project string, picked relatedTerms) ([]displaymodel.SearchResult, error) {
	if picked.NoLexemes || len(picked.Terms) == 0 {
		return nil, nil
	}
	tx, err := srv.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, recallMainMatchesQuery,
		append([]any{pgx.QueryExecModeCacheDescribe}, relatedMatchArguments(project, everyProjectViewer, picked)...)...)
	if err != nil {
		return nil, err
	}
	var matches relatedMatches
	for rows.Next() {
		var (
			kind, id string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
			rows.Close()
			return nil, err
		}
		matches.kinds, matches.ids = append(matches.kinds, kind), append(matches.ids, id)
		matches.writtenAt, matches.ranks = append(matches.writtenAt, written), append(matches.ranks, rank)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	response, err := srv.relatedSearch(ctx, tx, relatedKeywordStatement, project, everyProjectViewer, picked, matches, nil, false, nil)
	return response.Results, err
}

// recallMainRatio reads DISPATCH_RECALL_MAIN_RATIO, a/b with both whole and above 0, or answers
// ok false where it is unset.
func recallMainRatio(t *testing.T) (a, b int, ok bool) {
	t.Helper()
	setting := os.Getenv("DISPATCH_RECALL_MAIN_RATIO")
	if setting == "" {
		return 0, 0, false
	}
	numerator, denominator, found := strings.Cut(setting, "/")
	a, errA := strconv.Atoi(numerator)
	b, errB := strconv.Atoi(denominator)
	if !found || errA != nil || errB != nil || a <= 0 || b <= 0 {
		t.Fatalf("DISPATCH_RECALL_MAIN_RATIO is %q, want a/b with a and b whole numbers above 0", setting)
	}
	return a, b, true
}

// TestRelatedRecallOnDuplicates measures the check's recall of duplicates: for each pair of issues
// one was closed into ("Duplicate of", "Folded into" and the other wordings related-recall.sh
// reads), does the related-item check list the earlier-filed issue (the target), searching with
// the later-filed one's text as it was filed (the query) against every other issue of its
// project? The query is the closed issue (forward) or, when the issue it was closed into was filed
// later, that issue (reversed). Each pair is ranked three ways on the same loaded database: by the
// old 40-word OR query, by the check's keyword query, and by main's ranking of the check's
// matches (recallMainMatchesQuery). For each it prints the target's rank among the results, which
// kind of item took each of the three places and whether the target was listed, then each
// ranking's count per wording and over every pair.
//
// The counts are of the pairs whose target is open, which is the population R1 is about: a
// target already done is one the check deliberately ranks below every open item, so counting it
// would measure the rule the check applies against the rule it does not. Every pair is still
// replayed and printed; the pairs with a done target are counted apart.
// DISPATCH_RECALL_MAIN_RATIO, a/b, fails it where the check's keyword query lists fewer open
// targets than ⌈M × a / b⌉, M being main's count in the same run. DISPATCH_RECALL_MAIN_COUNT fails
// it where M is another number, since the floor was fitted to main's count on one load. The old
// query is reported and judged by neither; a pair whose old query ends with an error is printed
// with it and counted apart.
// DISPATCH_RECALL_TEMPLATE runs it on a copy of a load kept on the test server (recallLoaded).
func TestRelatedRecallOnDuplicates(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DISPATCH_RECALL_CORPUS")
	if path == "" {
		t.Skip("DISPATCH_RECALL_CORPUS must name a file scripts/related-recall.sh wrote")
	}
	ratioA, ratioB, judged := recallMainRatio(t)
	mainCount, countJudged := -1, false
	if setting := os.Getenv("DISPATCH_RECALL_MAIN_COUNT"); setting != "" {
		parsed, err := strconv.Atoi(setting)
		if err != nil || parsed < 0 {
			t.Fatalf("DISPATCH_RECALL_MAIN_COUNT is %q, want a whole number", setting)
		}
		mainCount, countJudged = parsed, true
	}
	corpus := readRecallCorpus(t, path)
	if len(corpus.pairs) == 0 {
		t.Fatal("the recall corpus holds no pair")
	}
	srv, database := recallLoaded(t, corpus)
	census := recallCensusOf(t, database, corpus.digest)
	ctx := context.Background()

	const oldQuery, headQuery, mainRanking = 0, 1, 2
	rankings := []string{"old 40-word OR query", "the check's keyword query", "main's ranking"}
	// listed[wording][ranking] counts the pairs whose target that ranking's search listed, over
	// the pairs R1 counts (the target open); pairs counts each wording's such pairs. everyPair
	// counts the same over every pair whatever its target's status, which is the number a run of
	// this harness at main answers, where every corpus issue is loaded open: the two runs are
	// compared on that line and on no other.
	listed := map[string][]int{}
	pairs := map[string]int{}
	everyPair := make([]int, len(rankings))
	// done counts the replayed pairs R1 leaves out: those whose target is already closed.
	done := 0
	// unanswered counts the pairs whose old query ended with an error, such as its statement bound,
	// and unansweredOpen those of them whose target is open: the other two rankings go on past
	// them, and the old query judges nothing.
	unanswered, unansweredOpen := 0, 0
	for _, pair := range corpus.pairs {
		restore := recallStagePair(t, database, corpus, pair)
		text := corpus.queryText(pair)
		picked, err := recallPick(ctx, srv, corpus.project, text, corpus.queryTitle(pair), pair.Query)
		if err != nil {
			t.Fatalf("pick terms for %s: %v", pair.Query, err)
		}
		searches := make([][]displaymodel.SearchResult, len(rankings))
		var oldErr error
		if searches[oldQuery], oldErr = recallOldSearch(ctx, srv, corpus.project, text); oldErr != nil {
			unanswered++
			if corpus.issues[pair.Target].Status != "done" {
				unansweredOpen++
			}
		}
		if searches[headQuery], err = recallNewSearch(ctx, srv, corpus.project, picked); err != nil {
			t.Fatalf("the check's keyword query for %s: %v", pair.Query, err)
		}
		if searches[mainRanking], err = recallMainSearch(ctx, srv, corpus.project, picked); err != nil {
			t.Fatalf("main's ranking for %s: %v", pair.Query, err)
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
		var report []string
		for index, results := range searches {
			if index == oldQuery && oldErr != nil {
				report = append(report, fmt.Sprintf("%s: did not answer: %v", rankings[index], oldErr))
				continue
			}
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
			report = append(report, fmt.Sprintf("%s: ranked %s, %s %v", rankings[index], rank, shown, items))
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
	t.Logf("pairs replayed: %d; counted (target open): %d; left out (target done): %d; the old query did not answer %d, %d of them with an open target",
		len(corpus.pairs), counted, done, unanswered, unansweredOpen)
	t.Logf("recall result on the load %+v: of the %d pairs whose target is open, the check's keyword query lists %d, main's ranking %d, the old 40-word OR query %d",
		census, counted, total[headQuery], total[mainRanking], total[oldQuery])
	if judged {
		need := (total[mainRanking]*ratioA + ratioB - 1) / ratioB
		if total[headQuery] < need {
			t.Errorf("the check's keyword query lists the target for %d of the %d pairs whose target is open, under the floor of ⌈%d × %d / %d⌉ = %d, main's ranking listing %d",
				total[headQuery], counted, total[mainRanking], ratioA, ratioB, need, total[mainRanking])
		}
	}
	if countJudged && total[mainRanking] != mainCount {
		t.Errorf("main's ranking lists the target for %d of the %d pairs whose target is open, want DISPATCH_RECALL_MAIN_COUNT's %d, the count the floor's ratio was fitted to",
			total[mainRanking], counted, mainCount)
	}
}

// TestRelatedCheckLatencyOnRecallCorpus times the check's stage 1 (term pick and keyword query)
// on the recall corpus, loaded as TestRelatedRecallOnDuplicates loads it, for one issue's own
// text (DISPATCH_RECALL_LATENCY_ISSUE names it) and for a 10,000-word spec built from the
// corpus's words: p50, p95 and max over 20 runs each, after one untimed run. It also times six
// refreshes of the project's term statistics, which the leased pass keeps for the release before,
// the first of them counting every item of the project.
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
	srv, database := recallLoaded(t, corpus)
	ctx := context.Background()

	var refreshes []time.Duration
	for range 6 {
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
