package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// TestTheRelatedChecksKeywordMatchReadsAStatusCommentAsItsReaderReadsIt: the check's keyword match
// matches a status comment by the words of its reader's projection of it, not by its stored words,
// as search does (relatedKeywordCoordination, searchBM25ReadSQL). The comment, on a BRK issue,
// names a PRIV issue on a line that alone holds one rare word, and a BRK issue on a line that alone
// holds another. For a reader of BRK who may not read PRIV, the match offers the comment for the
// BRK line's word and not for the PRIV line's. The control is the same match with the exclusion
// of the stored words removed: it offers the comment for the PRIV line's word, so the exclusion is
// what keeps that word from matching.
func TestTheRelatedChecksKeywordMatchReadsAStatusCommentAsItsReaderReadsIt(t *testing.T) {
	t.Parallel()
	const privateWord, visibleWord = "quillfrond", "zarvex"
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of a status change", nil)
	hidden := rig.issue(t, privateTestProject, "Child in another project", nil)
	visible := rig.issue(t, brokerTestProject, "Child in the same project", nil)
	comment := storeLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done` (`include_children`)\n"+
		"- "+visible+" moved from `"+visibleWord+"` to `done` (`include_children`)")
	rig.makePrivate(t)
	drainSearchItems(t, t.Context(), rig.database)
	viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}
	terms := func(word string) relatedTerms {
		return relatedTerms{TSQuery: "'" + word + "'", Terms: []relatedTerm{{Lexeme: word, IDF: 1}}}
	}
	offered := func(matches relatedMatches) bool {
		for index, id := range matches.ids {
			if matches.kinds[index] == "comment" && id == comment {
				return true
			}
		}
		return false
	}
	match := func(word string) relatedMatches {
		t.Helper()
		matches, err := relatedMatchKeywords(t.Context(), rig.database.Pool, brokerTestProject, viewer, terms(word))
		if err != nil {
			t.Fatalf("match %q: %v", word, err)
		}
		return matches
	}
	if !offered(match(visibleWord)) {
		t.Errorf("the match of %q does not offer the status comment %s, whose projection holds it", visibleWord, comment)
	}
	if offered(match(privateWord)) {
		t.Errorf("the match of %q offers the status comment %s by a word of the line that names %s, which the reader may not read", privateWord, comment, hidden)
	}

	unexcluded := strings.Replace(relatedKeywordMatchesQuery, relatedRawStatusCommentExclusion, "", 1)
	if unexcluded == relatedKeywordMatchesQuery {
		t.Fatal("the match holds no exclusion of a status comment's stored words to remove")
	}
	rows, err := rig.database.Pool.Query(t.Context(), unexcluded, relatedMatchArguments(brokerTestProject, viewer, terms(privateWord))...)
	if err != nil {
		t.Fatalf("match %q with the exclusion removed: %v", privateWord, err)
	}
	defer rows.Close()
	var control relatedMatches
	for rows.Next() {
		var (
			kind, id string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
			t.Fatal(err)
		}
		control.kinds, control.ids = append(control.kinds, kind), append(control.ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !offered(control) {
		t.Errorf("with the exclusion removed the match of %q does not offer the status comment %s: the fixture does not reach the exclusion", privateWord, comment)
	}
}
