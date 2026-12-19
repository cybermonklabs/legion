// as_of_visibility_test.go holds the one present-day read of a read at a cut: which nodes the
// reader may see. graph_nodes keeps no history of a node's visibility, so a read at a cut binds the
// visibility each node has now (asof.CutReadTables, refs.VisibleKind and refs.VisibleEnd), and an
// answer at a cut gives no node that the reader may not see today.
package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// setCommentVisibility sets the visibility of the node of the comment id with a direct update of
// graph_nodes, since no route writes a node's visibility.
func setCommentVisibility(t *testing.T, database *store.Store, id, visibility string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `update graph_nodes set visibility = $3 where kind = $1 and id = $2`,
		graphstore.KindComment, id, visibility)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the visibility of the node of the comment %s to %s: %d rows (%v), want 1", id, visibility, tag.RowsAffected(), err)
	}
}

// commentShownAt reports whether login's keyword search of word at cut (GET /api/v1/search with
// as_of) holds the comment id. It fails t unless the search answers 200 at the cut.
func commentShownAt(t *testing.T, handler http.Handler, login, word, id string, cut asof.Cut) bool {
	t.Helper()
	target := withAsOf(t, "/api/v1/search?"+keywords(word).Encode(), cut)
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s as %s: %s is %q, want the cut %s", target, login, contracts.DispatchAsOfHeader, named, cut)
	}
	page := decodeBody[displaymodel.SearchResponse](t, response)
	return slices.ContainsFunc(page.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "comment" && hit.ID == id })
}

// TestAReadAtACutSeesANodeByItsVisibilityNow: a read at a cut answers a node by the visibility the
// node has now, not the one it had at the cut. graph_nodes keeps its present-day read
// (asof.CutReadTables), and the route is GET /api/v1/search, a route of asOfEqualityRows whose
// statements at a cut carry refs.VisibilityMarker: each post kind's boundary binds refs.VisibleKind
// at the cut (searchAsOfBoundedPosts).
//
// Each row is a comment of alice's on one issue, with a word that only its body holds. Its node is
// written project, as every node Dispatch writes is, and the reverse row reserves it for its
// author before the cut. No route writes either change, so a direct update of graph_nodes makes
// each (setCommentVisibility). After the cut and the keyword table's fill past it, each row reads
// its word at the cut as alice, its author, and as bob, another person: once with the node's
// visibility as it was at the cut, and once more after a direct update changes it. A node that is
// project now is in both reads, and a node reserved for its author now is in alice's alone, at the
// same cut as before. The first reads show that each search finds the comment at the cut, so the
// second cannot pass because the search finds nothing.
func TestAReadAtACutSeesANodeByItsVisibilityNow(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASVN", "Read each node by its visibility now", "The visibility rows' issue.")
	// The world's comments are alice's (searchAtCutWorld.comment); bob is the other person
	// newTestServer seeds.
	const author, other = "alice", "bob"
	rows := []struct {
		name, word string
		// atTheCut is the node's visibility at the cut, and now the one a direct update gives it
		// after the cut.
		atTheCut, now string
		comment       string
	}{
		{name: "a node written project is reserved for its author after the cut", word: "heron",
			atTheCut: graphstore.VisibilityProject, now: graphstore.VisibilityAuthor},
		{name: "a node reserved for its author is made project after the cut", word: "cormorant",
			atTheCut: graphstore.VisibilityAuthor, now: graphstore.VisibilityProject},
	}
	for index := range rows {
		row := &rows[index]
		row.comment = w.comment(t, "The "+row.word+" waits on the harbour wall.")
		if row.atTheCut != graphstore.VisibilityProject {
			setCommentVisibility(t, w.database, row.comment, row.atTheCut)
		}
	}
	cut := w.cut(t)
	w.fill(t, cut)

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			// hold reads the row's word at the cut as each person while the node's visibility is
			// visibility: the author always sees the comment, and the other person only while its
			// node is project.
			hold := func(when, visibility string) {
				for _, login := range []string{author, other} {
					want := visibility == graphstore.VisibilityProject || login == author
					switch shown := commentShownAt(t, w.handler, login, row.word, row.comment, cut); {
					case shown && !want:
						t.Errorf("%s: %s's search of %q at the cut %s holds the comment %s, whose node is %s now, so only its author, %s, may see it",
							when, login, row.word, cut, row.comment, visibility, author)
					case !shown && want:
						t.Errorf("%s: %s's search of %q at the cut %s lacks the comment %s, whose node is %s now, which %s may see",
							when, login, row.word, cut, row.comment, visibility, login)
					}
				}
			}
			hold("with the node's visibility at the cut", row.atTheCut)
			setCommentVisibility(t, w.database, row.comment, row.now)
			hold("after the node's visibility changed", row.now)
		})
	}
}
