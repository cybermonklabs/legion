package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The rule of document_search: one row for each document, holding its latest version, however
// many versions it has. A project document written in 30 versions, each holding a word of its own
// that no other version holds, leaves one document_search row, at version 30. The keyword search
// (keywords_only, whose document arm reads document_search at this build: searchDocumentKeywordLeg)
// finds the word only the newest version holds and none that only an older one held, and a server
// with no room open on the database storetest.Restore made of it answers each search the same and
// holds the same row.
func TestDocumentSearchKeepsOneRowPerDocumentAcrossItsVersions(t *testing.T) {
	t.Parallel()
	cases := storetest.RuleCases(t, "document_search")
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "SRCH")
	const versions = 30
	word := func(version int) string { return fmt.Sprintf("plinth%c%cquor", 'a'+version/26, 'a'+version%26) }
	markdown := func(version int) string {
		return "# Search rule\n\nEvery version of this document holds one word that no other version holds.\n\n" +
			"The word of this version is " + word(version) + ".\n"
	}
	document := createProjectDocument(t, handler, "SRCH", "Search rule", markdown(1))
	for version := 2; version <= versions; version++ {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/SRCH/artifacts", map[string]any{
			"name": "Search rule", "content": markdown(version), "precondition": uploadBase(t, handler, document.ID),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write version %d: status=%d body=%s", version, response.Code, response.Body.String())
		}
	}
	if latest := latestVersion(t, database, document.ID); latest.Number != versions {
		t.Fatalf("the document's latest version is %d, want %d", latest.Number, versions)
	}

	requireOneSearchRow(t, database, document.ID, versions, "the source")
	searches := []struct {
		word  string
		found bool
	}{{word(versions), true}, {word(1), false}, {word(versions / 2), false}, {word(versions - 1), false}}
	answers := make([]string, len(searches))
	for index, search := range searches {
		answers[index] = keywordSearchResults(t, handler, search.word)
		if found := searchFound(t, answers[index], document.ID); found != search.found {
			t.Fatalf("a keyword search for %q found the document: %v, want %v; it answered %s", search.word, found, search.found, answers[index])
		}
	}
	cases.Pass("document_search", storetest.CaseRule)
	logTableSizes(t, database, "document-search-rule", []tableSizeItem{
		{"document_search", storetest.ItemRow}, {"document_search", storetest.ItemDocument},
	})

	restored := storetest.Restore(t, database)
	restoredHandler, _, _ := newTestServer(t, testServerOptions{store: restored, settle: time.Hour})
	requireOneSearchRow(t, restored, document.ID, versions, "the restore")
	for index, search := range searches {
		if got := keywordSearchResults(t, restoredHandler, search.word); got != answers[index] {
			t.Fatalf("a keyword search for %q answers otherwise from the restore:\n%s\nwant\n%s", search.word, got, answers[index])
		}
	}
	cases.Pass("document_search", storetest.CaseRestore)
}

// requireOneSearchRow fails unless document_search holds one row, the document's, at version.
func requireOneSearchRow(t *testing.T, database *store.Store, artifactID string, version int, stage string) {
	t.Helper()
	var rows, number int
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(number), 0), coalesce(max(artifact_id::text), '') from document_search
	`).Scan(&rows, &number, &held); err != nil {
		t.Fatalf("%s: read document_search: %v", stage, err)
	}
	if rows != 1 || held != artifactID || number != version {
		t.Fatalf("%s: document_search holds %d rows, the newest of %q at version %d, want one row, of %s at version %d",
			stage, rows, held, number, artifactID, version)
	}
}

// keywordSearchResults is the results of the keyword search for word (keywords_only), as JSON:
// the answer's results alone, since its time and its record's id differ from one search to the
// next.
func keywordSearchResults(t *testing.T, handler http.Handler, word string) string {
	t.Helper()
	answer := searchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {"true"}}.Encode())
	results, err := json.Marshal(answer.Results)
	if err != nil {
		t.Fatalf("encode the results of a search for %q: %v", word, err)
	}
	return string(results)
}

// searchFound reports whether the results hold the document.
func searchFound(t *testing.T, results, artifactID string) bool {
	t.Helper()
	var hits []displaymodel.SearchResult
	if err := json.Unmarshal([]byte(results), &hits); err != nil {
		t.Fatalf("decode search results: %v", err)
	}
	for _, hit := range hits {
		if hit.Kind == "document" && hit.ID == artifactID {
			return true
		}
	}
	return false
}
