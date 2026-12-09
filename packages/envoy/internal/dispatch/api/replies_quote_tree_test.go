package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

// threadRowPath is the dotted path, in GET target's answer, of the row of threadID in the list
// named list, failing the test when that list holds no such row. The rows come in the Inbox's own
// order, which the test does not set, so a row is found by its thread rather than by its place.
func threadRowPath(t *testing.T, handler http.Handler, target, list, threadID string) string {
	t.Helper()
	raw, held := valueAt(t, treesRequest(t, handler, target, false), list)
	if !held {
		t.Fatalf("GET %s carries no %s", target, list)
	}
	var rows []struct {
		ThreadID string `json:"thread_id"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("GET %s: %s is %s, not a list of rows", target, list, raw)
	}
	for index, row := range rows {
		if row.ThreadID == threadID {
			return list + "." + strconv.Itoa(index)
		}
	}
	t.Fatalf("GET %s lists no row of thread %s: %s", target, threadID, raw)
	return ""
}

// An Inbox row whose thread's root comment quotes a document carries the tree of that quote beside
// it under `Dispatch-Trees: 1` alone, on GET /api/v1/me/replies and on GET /api/v2/me/threads,
// which answer the one read (readMyReplies). The quote is read in the latest mode a document's
// text is read in, as the comment's own reads give it
// (TestAQuoteCarriesItsDisplayTreeOnlyUnderTheHeader). Without the header the row answers the
// anchor it answered before the tree was added: the same members, the same quote, artifact, mark
// and version, and no tree. A row whose root quotes nothing carries no anchor either way.
func TestAnAnchoredInboxRowCarriesItsQuoteTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Inbox quote trees", "The quick brown fox.")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	anchored := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Which fox?", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
	}, "alice")
	sessionComment(t, handler, comments, map[string]any{"body": "The quick one.", "reply_to": anchored.ID})
	plain := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Ship it on Friday?"}, "alice")
	sessionComment(t, handler, comments, map[string]any{"body": "Friday works.", "reply_to": plain.ID})

	for _, read := range []struct{ name, target, list string }{
		{"the v1 replies read", "/api/v1/me/replies", "rows"},
		{"the v2 threads read", "/api/v2/me/threads", "items"},
	} {
		t.Run(read.name, func(t *testing.T) {
			anchor := threadRowPath(t, handler, read.target, read.list, anchored.ID) + ".anchor"
			if quote, _ := valueAt(t, treesRequest(t, handler, read.target, false), anchor+".quote"); string(quote) != `"brown fox"` {
				t.Fatalf("GET %s: %s.quote is %s, want the root's quote \"brown fox\"", read.target, anchor, quote)
			}
			requireDisplayTree(t, handler, read.target, anchor+".quote", anchor+".quote_tree")
			requireAnsweredAlikeButTheTrees(t, handler, read.target, anchor, "quote_tree")

			unanchored := threadRowPath(t, handler, read.target, read.list, plain.ID) + ".anchor"
			for _, trees := range []bool{false, true} {
				if value, held := valueAt(t, treesRequest(t, handler, read.target, trees), unanchored); held {
					t.Errorf("GET %s (trees=%v): the unanchored thread's row carries %s = %s", read.target, trees, unanchored, value)
				}
			}
		})
	}
}
