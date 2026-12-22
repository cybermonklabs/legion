package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestTheRelatedChecksKeywordLegMatchesSearchItemsAndNotTheItemsOwnColumn: the check's keyword
// leg matches an item by its row of search_items, the index the search items worker keeps after
// each write commits (relatedKeywordMatches), and never by the item's own search column, which a
// trigger keeps inside the write. Two issues of one project are written and taken by the worker,
// and then each one's row of search_items is rewritten under it, with no queue row left to take
// it back: the first's row holds the text's one rare word, which its own column does not; the
// second's own column holds the word, which its row no longer does. The check of that word offers
// the first alone. A leg that reads the items' own columns offers the second alone.
func TestTheRelatedChecksKeywordLegMatchesSearchItemsAndNotTheItemsOwnColumn(t *testing.T) {
	t.Parallel()
	const word = "Zorblaxian"
	handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "SITEMS")
	keys := seedRelatedTitles(t, database, "SITEMS", []string{
		"Harbour lantern rota", word + " harbour lantern rota", "Quarry ledger audit", "Orchard crate weights",
	})
	indexed, stale := keys[0], keys[1]
	drainSearchItems(t, t.Context(), database)
	seedExec(t, database, "the first issue's row of search_items, holding the word its own column does not", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, indexed, word+" harbour lantern rota")
	seedExec(t, database, "the second issue's row of search_items, without the word its own column holds", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, stale, "Harbour lantern rota")

	suggestions := awaitRelatedCheck(t, directServer(deps),
		relatedInput{project: "SITEMS", text: word, viewer: fixedRelatedViewer(everyProjectViewer)})
	if got := relatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{indexed}) {
		t.Fatalf("the check of %q offers %v (%+v), want %s alone: its row of search_items holds the word, and %s's own column alone holds it",
			word, got, suggestions, indexed, stale)
	}
}

// TestTheRelatedChecksKeywordLegOffersNoAuthorOnlyItemOfAnotherPerson: the check's keyword leg
// reads search_items under the visibility test of a reader who proves no author (relatedSearch),
// so of two issues alice filed with one title, the one she keeps to herself is offered to bob by
// no keyword match, and its twin, which every reader of the project reads, is. The control is the
// same check before the one is kept to her: it offers both, so the fixture matches the check's
// text.
func TestTheRelatedChecksKeywordLegOffersNoAuthorOnlyItemOfAnotherPerson(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held()})
	createSuggestionProject(t, handler, "TWINS")
	const title = "Zymurgy ledger totals drift each quarter"
	shared := createSearchIssue(t, handler, "TWINS", title, "")
	kept := createSearchIssue(t, handler, "TWINS", title, "")
	offered := func(what string) []string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/TWINS/related",
			map[string]any{"title": "Zymurgy ledger totals", "keywords_only": true}, "bob")
		if response.Code != http.StatusOK {
			t.Fatalf("bob's check %s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return relatedOwnerKeys(decodeBody[displaymodel.Suggestions](t, response).Related)
	}
	if got := offered("before either issue is kept to its author"); !slices.Contains(got, shared) || !slices.Contains(got, kept) {
		t.Fatalf("the check offers %v before either issue is kept to its author, want both %s and %s", got, shared, kept)
	}
	reserveForItsAuthor(t, database, graphstore.KindIssue, kept)
	if got := offered("once " + kept + " is kept to its author"); !slices.Equal(got, []string{shared}) {
		t.Fatalf("the check offers %v once %s is kept to alice, want %s alone", got, kept, shared)
	}
}
