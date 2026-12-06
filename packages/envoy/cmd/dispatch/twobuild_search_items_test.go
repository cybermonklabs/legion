//go:build twobuild

// The search half of the two-build suite: each build's keyword search, related-item check and
// near-copy gate over what the other build wrote, and the search table both builds write while they
// serve one database (twobuild_harness_test.go holds the harness every half starts its builds with).

package main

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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── search across two builds ─────────────────────────────────────────────

// The release before and this build serve one database at once, as a roll runs them, and each
// finds by keyword what the other wrote. The release before (the previous build) keeps
// search_items from search_items_queue, which the triggers fill inside each write, with a drain in
// each of its processes, and its keyword search, related-item check and near-copy gate read the
// per-table search columns, document_search, issues.title_lexemes and search_term_stats, which the
// triggers keep. This build keeps search_items and its term statistics with one worker under the
// hold search-items-index (api.RunSearchItemsIndex), which reads the event log and takes the
// queue's rows as well, and its related-item check and near-copy gate read search_items; its
// keyword search's arms still read the per-table columns. Through each build the row writes an
// issue, a comment and an ask on it, and a document uploaded to it, each holding words no other
// item of the project holds (searchWords):
//
//   - What the previous build wrote, this build finds once its worker has taken every event the
//     log holds (awaitSearchTableWorker): its keyword search finds each item by its word, its
//     related-item check names each item but the issue's spec, and its near-copy gate refuses a
//     copy of the issue, naming it.
//   - What this build wrote, the previous build finds in the same three ways, through the
//     structures the triggers keep for it (D2).
//   - Then both builds write at once (churnBothBuilds): comments on both issues, more between them
//     than one batch of either queue, and edits through each build of both issues' titles, both
//     comments and both uploaded documents, while the previous build's drain and this build's
//     worker both take the queue. Once the two have drained (searchTableWork), each item's row of
//     search_items is the row the live tables give it, read apart from the store's own read
//     (searchtest.ExpectedItemsQuery), with an issue's title lexemes as its trigger keeps them in
//     issues.title_lexemes, which the release before's drain never writes: no batch of either
//     build wrote an older state over a newer one, since each takes lockSearchItemsQuery before it
//     reads. The project's term statistics are what store.RebuildSearchItemsTerms makes of
//     search_items: the worker moves them from what it counted of each item
//     (search_items_counted), never from a row the release before's drain wrote, which moves no
//     statistics. And search_items_queue and search_term_queue each come to hold at most one
//     batch (store.SearchItemsQueueBatch): this build's worker takes the first in its batches and
//     runs the related terms refresh's step on the second after each pass that found rows in it.
//     Each build's own related terms refresh also runs a pass every ten minutes
//     (api.SearchTermStatsInterval), so in a run that takes that long either may be what drains
//     the second.
//
// The previous build is the one the harness opens (openPreviousBuild): in the dispatch-two-builds
// job the newest legion-envoy-v* release in main's history, and in dispatch-two-builds-same this
// tree, where whichever process holds the hold runs the worker and every row reads the same.
func TestTheReleaseBeforeSearchesWhatEitherBuildWrote(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "SRCH")
	previous.createProject(t, project, "Search across two builds")
	written := []searchedWrites{
		writeSearchedItems(t, previous, builds.previousName(), project, previousSearchWords),
		writeSearchedItems(t, current, builds.currentName(), project, currentSearchWords),
	}

	t.Run("the previous build's writes, read by this build", func(t *testing.T) {
		awaitSearchTableWorker(t, builds, "the previous build's writes among them")
		requireFoundByBuild(t, current, builds.currentName(), project, written[0])
	})
	t.Run("this build's writes, read by the previous build", func(t *testing.T) {
		requireFoundByBuild(t, previous, builds.previousName(), project, written[1])
	})
	t.Run("both builds write the search table at once", func(t *testing.T) {
		churnBothBuilds(t, builds, written)
		work := testwait.Until(t, "both builds' writers of search_items to drain: the worker's cursor at the newest event, no `keyword` mark, no row of search_items_queue and no document settlement owed",
			func() (searchTableWork, bool) {
				work := readSearchTableWork(t, builds)
				return work, work.drained()
			})
		t.Logf("drained: %s", work)
		requireSearchTableRowsLive(t, builds, project)
		requireSearchTermsRebuilt(t, builds, project)
		queues := testwait.Until(t, fmt.Sprintf("search_items_queue and search_term_queue to hold at most one batch (%d rows) each", store.SearchItemsQueueBatch),
			func() (searchQueueLengths, bool) {
				queues := readSearchQueueLengths(t, builds)
				return queues, queues.items <= store.SearchItemsQueueBatch && queues.terms <= store.SearchItemsQueueBatch
			})
		t.Logf("after the churn: %s", queues)
	})
}

// ───── what each build writes ───────────────────────────────────────────────

// searchWords are the words one build's writes hold that no other item of the row's project holds,
// so each finds the one item written with it: three in the issue's title, two in its spec, and one
// each in the comment, the ask and the document on the issue. They are made up, so no other text
// of the project holds them, and spelt in letters alone, so the related-item check takes each for
// a word (relatedNoise drops numbers and hashes).
type searchWords struct {
	title                  [3]string
	spec                   [2]string
	comment, ask, document string
}

var (
	previousSearchWords = searchWords{
		title:   [3]string{"quorvane", "telmisk", "brandolet"},
		spec:    [2]string{"obrintal", "wexferd"},
		comment: "frundlemark", ask: "plovestrin", document: "yarrowind",
	}
	currentSearchWords = searchWords{
		title:   [3]string{"zanthiver", "mollusket", "crabwine"},
		spec:    [2]string{"dulcamire", "porthenix"},
		comment: "glimmerholt", ask: "vexbrindle", document: "snorkelpan",
	}
)

// searchedItem is one item a build wrote: its kind and id as search and the related-item check name
// it, the word only it holds, and whether the related-item check names it for that word. The check
// keeps one item of each owner and lists an issue's own document only where no other item of the
// issue reached its page (api/suggestions.go), and an issue's vector holds its spec's words beside
// its title's, so for a word of the spec the check names the issue and not its spec.
type searchedItem struct {
	kind, id, word string
	related        bool
}

func (i searchedItem) String() string { return i.kind + " " + i.id }

// searchedWrites is what one build wrote for the reads: the issue's key, its title and spec as
// written, the ids of its comment and of the document uploaded to it, which the churn edits, and
// every item.
type searchedWrites struct {
	build             string
	issue             string
	title, spec       string
	comment, document string
	items             []searchedItem
}

// writeSearchedItems writes through writer, in project, an issue whose title and spec hold the
// title's and the spec's words, and on it a comment, an ask and an uploaded document, each holding
// its own word. The issue is forced past the near-copy gate, which has nothing to refuse it for:
// no other item holds its words.
func writeSearchedItems(t *testing.T, writer *dispatchProcess, build, project string, words searchWords) searchedWrites {
	t.Helper()
	written := searchedWrites{
		build: build,
		title: strings.Join(words.title[:], " "),
		spec:  "# Spec\n\nThe " + words.spec[0] + " of the " + words.spec[1] + ".\n",
	}
	issue, spec := writer.createIssueIn(t, project, written.title, written.spec)
	written.issue = issue
	idOf := func(what string, answer []byte) string {
		t.Helper()
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(answer, &created); err != nil || created.ID == "" {
			t.Fatalf("the %s's %s on %s: %v: %s", build, what, issue, err, answer)
		}
		return created.ID
	}
	written.comment = idOf("comment", writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		jsonBody(t, map[string]any{"body": "The " + words.comment + " note."}), http.StatusCreated))
	ask := idOf("ask", writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		jsonBody(t, map[string]any{
			"question": "Does the " + words.ask + " go first?",
			"options":  []map[string]string{{"label": "It does"}, {"label": "It does not"}},
		}), http.StatusCreated))
	uploaded := writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		jsonBody(t, map[string]any{"name": "notes.md", "content": "# Notes\n\nThe " + words.document + " record.\n"}), http.StatusCreated)
	var upload struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded, &upload); err != nil || upload.Artifact.ID == "" {
		t.Fatalf("the %s's upload to %s: %v: %s", build, issue, err, uploaded)
	}
	written.document = upload.Artifact.ID
	written.items = []searchedItem{
		{kind: "issue", id: issue, word: words.title[0], related: true},
		{kind: "document", id: spec, word: words.spec[0]},
		{kind: "comment", id: written.comment, word: words.comment, related: true},
		{kind: "ask", id: ask, word: words.ask, related: true},
		{kind: "document", id: written.document, word: words.document, related: true},
	}
	return written
}

// ───── what each build reads ────────────────────────────────────────────────

// awaitSearchTableWorker waits until this build's search table worker has taken every event the
// log holds now: its cursor (search_items_cursor.event_id, store.SearchItemsCursor) at or past the
// newest event's id. Only this build runs the worker; the release before writes search_items from
// the queue alone, so a row of search_items is no sign that this build's worker took the write.
func awaitSearchTableWorker(t *testing.T, builds *twoBuilds, what string) {
	t.Helper()
	var newest int64
	if err := builds.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the search table's worker to take every event up to %d, %s", newest, what), func() (int64, bool) {
		cursor, _, err := builds.database.SearchItemsCursor(context.Background())
		if err != nil {
			t.Fatalf("read the search table worker's cursor: %v", err)
		}
		return cursor, cursor >= newest
	})
}

// requireFoundByBuild requires reader to find each item of written: its keyword search by the
// item's word, its related-item check by the same word wherever the check names that item, and its
// near-copy gate to refuse a copy of written's issue, naming it (requireNearCopyRefused). Each read
// is asked until it answers the item: a related-item check that ran out of its allowance answers
// not_made rather than none.
func requireFoundByBuild(t *testing.T, reader *dispatchProcess, readerName, project string, written searchedWrites) {
	t.Helper()
	for _, item := range written.items {
		testwait.Until(t, fmt.Sprintf("the %s's keyword search for %q to find the %s's %s", readerName, item.word, written.build, item),
			func() ([]string, bool) {
				hits := keywordHits(t, reader, project, item.word)
				return hits, slices.Contains(hits, item.String())
			})
		if !item.related {
			continue
		}
		testwait.Until(t, fmt.Sprintf("the %s's related-item check for %q to name the %s's %s", readerName, item.word, written.build, item),
			func() (relatedAnswer, bool) {
				answer := relatedCheck(t, reader, project, item.word)
				return answer, slices.Contains(answer.items, item.String())
			})
	}
	requireNearCopyRefused(t, reader, readerName, project, written)
}

// keywordHits is every item reader's keyword search answers in project for q
// (GET /api/v1/search, which with no embedder configured searches by keyword alone), as
// `kind id`, in the order it answers them.
func keywordHits(t *testing.T, reader *dispatchProcess, project, q string) []string {
	t.Helper()
	var answer struct {
		Results []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"results"`
	}
	getJSON(t, reader, "/api/v1/search?"+url.Values{"project": {project}, "q": {q}}.Encode(), &answer)
	hits := make([]string, 0, len(answer.Results))
	for _, result := range answer.Results {
		hits = append(hits, result.Kind+" "+result.ID)
	}
	return hits
}

// relatedAnswer is what a related-item check answered: its outcome and each item it names, as
// `kind id`.
type relatedAnswer struct {
	outcome string
	items   []string
}

func (a relatedAnswer) String() string {
	return fmt.Sprintf("outcome %q, related %q", a.outcome, a.items)
}

// relatedCheck runs reader's related-item check in project over word as a title
// (GET /api/v1/projects/{key}/related), by keywords alone, which both builds search by with no
// embedder configured.
func relatedCheck(t *testing.T, reader *dispatchProcess, project, word string) relatedAnswer {
	t.Helper()
	var answer struct {
		Outcome string `json:"outcome"`
		Related []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"related"`
	}
	getJSON(t, reader, "/api/v1/projects/"+project+"/related?"+url.Values{"title": {word}, "keywords_only": {"true"}}.Encode(), &answer)
	related := relatedAnswer{outcome: answer.Outcome, items: make([]string, 0, len(answer.Related))}
	for _, item := range answer.Related {
		related.items = append(related.items, item.Kind+" "+item.ID)
	}
	return related
}

// requireNearCopyRefused creates through reader, unforced, an issue of project whose title and spec
// are written's issue's, and requires 409 POSSIBLE_DUPLICATE naming that issue among its
// candidates. A create the gate answered and let in fails the test at once. A create whose gate did
// not answer within its bound is let in all the same and says so in
// advice.suggestions.near_copy_check (D4); it is tried again, and the copy it left is one more
// candidate beside the issue the refusal must still name.
func requireNearCopyRefused(t *testing.T, reader *dispatchProcess, readerName, project string, written searchedWrites) {
	t.Helper()
	body := jsonBody(t, map[string]any{"project": project, "title": written.title, "spec": written.spec})
	testwait.Until(t, fmt.Sprintf("the %s's near-copy gate to refuse a copy of the %s's issue %s", readerName, written.build, written.issue),
		func() (httpAnswer, bool) {
			answer := reader.send(t, http.MethodPost, "/api/v1/issues", body, asUser(dispatchTestLogin))
			switch answer.status {
			case http.StatusConflict:
				var refused struct {
					Code       string `json:"code"`
					Candidates []struct {
						Key string `json:"key"`
					} `json:"candidates"`
				}
				if err := json.Unmarshal(answer.body, &refused); err != nil {
					t.Fatalf("decode the %s's refusal of a copy of %s: %v: %s", readerName, written.issue, err, answer)
				}
				named := false
				for _, candidate := range refused.Candidates {
					named = named || candidate.Key == written.issue
				}
				if refused.Code != "POSSIBLE_DUPLICATE" || !named {
					t.Fatalf("the %s refused a copy of the %s's issue %s with %s; want POSSIBLE_DUPLICATE naming %s",
						readerName, written.build, written.issue, answer, written.issue)
				}
				return answer, true
			case http.StatusCreated:
				var created struct {
					Key    string `json:"key"`
					Advice struct {
						Suggestions struct {
							NearCopyCheck string `json:"near_copy_check"`
						} `json:"suggestions"`
					} `json:"advice"`
				}
				if err := json.Unmarshal(answer.body, &created); err != nil {
					t.Fatalf("decode the %s's create of a copy of %s: %v: %s", readerName, written.issue, err, answer)
				}
				if created.Advice.Suggestions.NearCopyCheck == "" {
					t.Fatalf("the %s's near-copy gate let a copy of the %s's issue %s in as %s: %s",
						readerName, written.build, written.issue, created.Key, answer)
				}
				t.Logf("the %s's near-copy gate did not answer the copy, written as %s: %s",
					readerName, created.Key, created.Advice.Suggestions.NearCopyCheck)
			default:
				t.Fatalf("the %s's create of a copy of %s: %s; want 409 POSSIBLE_DUPLICATE", readerName, written.issue, answer)
			}
			return answer, false
		})
}

// ───── both builds writing the search table ─────────────────────────────────

const (
	// churnWriters is how many writers of comments each build runs at once in the churn.
	churnWriters = 2
	// churnComments is how many comments each of them posts: its share of one batch of either
	// queue, and five more. Each comment is a row of search_items_queue and one of
	// search_term_queue, so the 2 × churnWriters writers' comments alone are more rows of each
	// queue than one batch (520 against 500), and a queue no build drained would end past it.
	churnComments = store.SearchItemsQueueBatch/(2*churnWriters) + 5
	// churnRounds is how many times each build retitles both issues and edits both comments, and
	// how many appends the two uploaded documents take, through each build in turn.
	churnRounds = 4
)

// churnBothBuilds writes through both builds at once while the release before's drain and this
// build's worker both take what the writes queue: churnWriters writers on each build post
// churnComments comments each on that build's issue; one editor on each build retitles both issues
// and edits both comments churnRounds times; and the test's own goroutine appends a paragraph to
// both uploaded documents churnRounds times, through each build in turn, then waits until each
// document owes no settlement. Every body is made here, on the test's goroutine, before the
// writers start; a writer only sends, and reports a write that failed rather than failing the
// test.
func churnBothBuilds(t *testing.T, builds *twoBuilds, written []searchedWrites) {
	t.Helper()
	processes := []*dispatchProcess{builds.previous(), builds.current()}
	names := []string{builds.previousName(), builds.currentName()}
	type write struct{ method, path, body string }
	comments := make([][][]write, len(processes))
	edits := make([][]write, len(processes))
	for b := range processes {
		comments[b] = make([][]write, churnWriters)
		for writer := range churnWriters {
			for n := range churnComments {
				comments[b][writer] = append(comments[b][writer], write{http.MethodPost, "/api/v1/issues/" + written[b].issue + "/comments",
					jsonBody(t, map[string]any{"body": fmt.Sprintf("Churn comment %d of writer %d through the %s.", n, writer, names[b])})})
			}
		}
		for round := range churnRounds {
			for _, side := range written {
				edits[b] = append(edits[b],
					write{http.MethodPatch, "/api/v1/issues/" + side.issue,
						jsonBody(t, map[string]any{"title": fmt.Sprintf("%s, retitled %d through the %s", side.title, round, names[b])})},
					write{http.MethodPatch, "/api/v1/comments/" + side.comment,
						jsonBody(t, map[string]any{"body": fmt.Sprintf("The note edited %d through the %s.", round, names[b])})})
			}
		}
	}
	failures := make(chan string, len(processes)*(churnWriters+1))
	var writers sync.WaitGroup
	send := func(b int, writes []write) {
		defer writers.Done()
		for _, w := range writes {
			answer, err := processes[b].trySend(w.method, w.path, w.body, asUser(dispatchTestLogin))
			if err == nil && answer.status/100 == 2 {
				continue
			}
			if err != nil {
				failures <- fmt.Sprintf("%s %s through the %s: %v", w.method, w.path, names[b], err)
			} else {
				failures <- fmt.Sprintf("%s %s through the %s: %s", w.method, w.path, names[b], answer)
			}
			return
		}
	}
	for b := range processes {
		for writer := range churnWriters {
			writers.Add(1)
			go send(b, comments[b][writer])
		}
		writers.Add(1)
		go send(b, edits[b])
	}
	for round := range churnRounds {
		for _, side := range written {
			appendParagraph(t, processes[round%len(processes)], side.document,
				fmt.Sprintf("Appended %d through the %s.", round, names[round%len(processes)]))
		}
	}
	writers.Wait()
	close(failures)
	for failure := range failures {
		t.Error(failure)
	}
	if t.Failed() {
		t.FailNow()
	}
	for _, side := range written {
		waitForSettled(t, builds, side.document)
	}
}

// searchTableWork is what is left for the writers of search_items: the newest event and the
// worker's cursor, the `keyword` marks and the rows of search_items_queue no batch has taken, and
// the document settlements owed, each of which writes a version, and so an event, once it runs.
type searchTableWork struct {
	newest, cursor                 int64
	marks, queued, settlementsOwed int64
}

func (w searchTableWork) String() string {
	return fmt.Sprintf("newest event %d, cursor %d, %d keyword marks, %d rows of search_items_queue, %d settlements owed",
		w.newest, w.cursor, w.marks, w.queued, w.settlementsOwed)
}

// drained reports whether both builds' writers have taken everything: the cursor at the newest
// event and nothing else left. A row of the queue the release before's drain took is gone only
// once that batch committed its write, so an empty queue leaves no batch of it to land after.
func (w searchTableWork) drained() bool {
	return w.cursor >= w.newest && w.marks == 0 && w.queued == 0 && w.settlementsOwed == 0
}

func readSearchTableWork(t *testing.T, builds *twoBuilds) searchTableWork {
	t.Helper()
	var work searchTableWork
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select (select coalesce(max(id), 0) from events),
		       (select event_id from search_items_cursor where id = 1),
		       (select count(*) from search_upkeep_marks where source = 'keyword'),
		       (select count(*) from search_items_queue),
		       (select count(*) from doc_settlements_pending)`).
		Scan(&work.newest, &work.cursor, &work.marks, &work.queued, &work.settlementsOwed); err != nil {
		t.Fatalf("read what is left for the search table's writers: %v", err)
	}
	return work
}

// searchTableRow is one item's row of search_items as text, column by column in
// searchTableColumns' order, so that two readings compare as arrays.
type searchTableRow [12]string

var searchTableColumns = [12]string{
	"kind", "id", "project_key", "issue_key", "author", "written_at", "node_kind", "node_id", "name", "text", "search",
	"title_lexemes",
}

// searchTableKey is an item as search_items keys it.
type searchTableKey struct{ kind, id string }

// searchTableRows reads query's rows for project - kind, id, project_key, issue_key, author,
// written_at, node_kind, node_id, two name parts, text, search, title_lexemes - making each one's
// name of its parts with name.
func searchTableRows(t *testing.T, builds *twoBuilds, what, query, project string, name func(kind, first, second string) string) map[searchTableKey]searchTableRow {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), query, project)
	if err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	defer rows.Close()
	orNull := func(value *string) string {
		if value == nil {
			return "<null>"
		}
		return *value
	}
	read := map[searchTableKey]searchTableRow{}
	for rows.Next() {
		var kind, id, nodeKind, nodeID, first, second, text, search string
		var projectKey, issueKey, author, titleLexemes *string
		var writtenAt time.Time
		if err := rows.Scan(&kind, &id, &projectKey, &issueKey, &author, &writtenAt, &nodeKind, &nodeID,
			&first, &second, &text, &search, &titleLexemes); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		key := searchTableKey{kind, id}
		if _, twice := read[key]; twice {
			t.Fatalf("%s holds %s %s twice", what, kind, id)
		}
		read[key] = searchTableRow{kind, id, orNull(projectKey), orNull(issueKey), orNull(author),
			writtenAt.UTC().Format(time.RFC3339Nano), nodeKind, nodeID, name(kind, first, second), text, search,
			orNull(titleLexemes)}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return read
}

// requireSearchTableRowsLive holds project's rows of search_items to the rows the live tables give
// its items, row for row and column for column: an item with no row, a row of no item, and every
// column a row holds otherwise fail the test.
func requireSearchTableRowsLive(t *testing.T, builds *twoBuilds, project string) {
	t.Helper()
	stored := searchTableRows(t, builds, "project "+project+"'s rows of search_items", `
		select kind, id, project_key, issue_key, author::text, written_at, node_kind, node_id, '', name, text, search::text,
		       title_lexemes::text
		  from search_items
		 where project_key = $1`, project, func(_, _, name string) string { return name })
	live := searchTableRows(t, builds, "the rows the live tables give project "+project+"'s items", `
		select kind, id, project_key, issue_key, author, written_at, node_kind, node_id, first, second, text, search,
		       case when kind = 'issue' then (select i.title_lexemes::text from issues i where i.key = e.id) end
		  from (`+searchtest.ExpectedItemsQuery+`) e
		 where e.project_key = $1`, project, func(kind, first, second string) string {
		switch kind {
		case "issue":
			return store.SearchNameOfIssue(first, second)
		case "document":
			return store.SearchNameOfDocument(first, second)
		}
		return ""
	})
	t.Logf("project %s: %d rows of search_items, %d items in the live tables", project, len(stored), len(live))
	for key, want := range live {
		row, held := stored[key]
		if !held {
			t.Errorf("search_items holds no row of %s %s", key.kind, key.id)
			continue
		}
		for column := range searchTableColumns {
			if row[column] != want[column] {
				t.Errorf("%s %s: search_items' %s is %.200q; the live tables give %.200q",
					key.kind, key.id, searchTableColumns[column], row[column], want[column])
			}
		}
	}
	for key := range stored {
		if _, wanted := live[key]; !wanted {
			t.Errorf("search_items holds a row of %s %s, which the live tables give no row", key.kind, key.id)
		}
	}
}

// searchTerms is a project's term statistics as text: its lexemes with how many items hold each
// (search_items_terms), its totals row (search_items_term_totals), and each item counted with its
// lexemes (search_items_counted).
type searchTerms struct {
	lexemes, totals, counted string
}

func readSearchTerms(t *testing.T, builds *twoBuilds, project string) searchTerms {
	t.Helper()
	var terms searchTerms
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(lexeme || ':' || ndoc, ' ' order by lexeme) from search_items_terms where project_key = $1), ''),
		       coalesce((select items || ' items, ' || lexemes || ' lexemes' from search_items_term_totals where project_key = $1), '<no row>'),
		       coalesce((select string_agg(kind || ' ' || id || ' ' || lexemes::text, E'\n' order by kind, id)
		                   from search_items_counted where project_key = $1), '')`, project).
		Scan(&terms.lexemes, &terms.totals, &terms.counted); err != nil {
		t.Fatalf("read project %s's search term statistics: %v", project, err)
	}
	return terms
}

// requireSearchTermsRebuilt holds project's term statistics, as both builds' writes left them, to
// what store.RebuildSearchItemsTerms makes of the project's rows of search_items, which it is then
// left holding.
func requireSearchTermsRebuilt(t *testing.T, builds *twoBuilds, project string) {
	t.Helper()
	held := readSearchTerms(t, builds, project)
	if err := builds.database.RebuildSearchItemsTerms(context.Background(), project); err != nil {
		t.Fatalf("rebuild project %s's search term statistics: %v", project, err)
	}
	built := readSearchTerms(t, builds, project)
	if held.totals != built.totals {
		t.Errorf("search_items_term_totals of project %s holds %s; its rebuild makes %s", project, held.totals, built.totals)
	}
	if held.lexemes != built.lexemes {
		t.Errorf("search_items_terms of project %s holds %.400q; its rebuild makes %.400q", project, held.lexemes, built.lexemes)
	}
	if held.counted != built.counted {
		t.Errorf("search_items_counted of project %s holds %.400q; its rebuild makes %.400q", project, held.counted, built.counted)
	}
}

// searchQueueLengths is how many rows each of the two queues the kept triggers fill holds.
type searchQueueLengths struct{ items, terms int64 }

func (q searchQueueLengths) String() string {
	return fmt.Sprintf("search_items_queue holds %d rows, search_term_queue %d", q.items, q.terms)
}

func readSearchQueueLengths(t *testing.T, builds *twoBuilds) searchQueueLengths {
	t.Helper()
	var queues searchQueueLengths
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select (select count(*) from search_items_queue), (select count(*) from search_term_queue)`).
		Scan(&queues.items, &queues.terms); err != nil {
		t.Fatalf("read the search queues' lengths: %v", err)
	}
	return queues
}
