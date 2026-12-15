package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// unreadableAskQuestion is the question of the block ask these tests read, as its row holds it.
const unreadableAskQuestion = "Pay $n$ now?"

// seedUnreadableAsk seeds the block ask these tests read on handler, in its issue's spec.
func seedUnreadableAsk(t *testing.T, handler http.Handler, title string) (issueKey, artifactID, askID string) {
	t.Helper()
	issue, askID := seedBlockAsk(t, handler, title, "cost",
		":::ask{#cost urgency=\"med\"}\nPay \\$n\\$ now?\n\n- Yes\n- No\n:::\n", unreadableAskQuestion)
	return issue.Key, issue.PrimaryArtifactID, askID
}

// faultyDocumentLoads is the database's store of documents with one fault: every fold of a
// document's stored history panics (LoadDocument), or every read of a document's stamp fails as
// the database's would (DocumentStamp).
type faultyDocumentLoads struct {
	docs.VersionedStore
	foldPanics, stampFails bool
}

func (s faultyDocumentLoads) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	if s.foldPanics {
		panic("injected: the fold of the stored history panics")
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s faultyDocumentLoads) DocumentStamp(ctx context.Context, room string) (docs.DocumentStamp, error) {
	if s.stampFails {
		return docs.DocumentStamp{}, errors.New("injected: the database refused the read")
	}
	return s.VersionedStore.DocumentStamp(ctx, room)
}

// A block ask whose document's fold panics, a fault of the document's history and neither the
// store's nor a room's, reads its row's texts on the ask and the issue's ask list rather than
// failing them, as a server that reads no document for them does. A store that does not answer the
// document's read still fails the ask's read, 503 DOC_SERVICE_UNAVAILABLE.
func TestABlockAskWhoseDocumentFoldPanicsReadsItsRowsTexts(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issueKey, _, askID := seedUnreadableAsk(t, handler, "A fold that panics")

	panicking := readingServer(t, database, faultyDocumentLoads{VersionedStore: docs.NewPgVersioned(database), foldPanics: true}, nil)
	requireRowTree(t, treesRequest(t, panicking, "/api/v1/asks/"+askID, true), "ask.question_tree", unreadableAskQuestion)
	list := treesRequest(t, panicking, "/api/v1/issues/"+issueKey+"/asks?state=all", true)
	requireRowTree(t, list, listedAt(t, list, askID)+".question_tree", unreadableAskQuestion)

	refusing := readingServer(t, database, faultyDocumentLoads{VersionedStore: docs.NewPgVersioned(database), stampFails: true}, nil)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/asks/"+askID, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	refusing.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"DOC_SERVICE_UNAVAILABLE"`) {
		t.Fatalf("the ask read over a store that refuses the document answered %d %s, want 503 DOC_SERVICE_UNAVAILABLE",
			response.Code, response.Body.String())
	}
}

// A block ask read at a cut whose version of its document holds no text, no markdown, no bytes and
// no hash, reads its row's texts rather than failing on that version.
func TestABlockAskAtACutWhoseVersionHoldsNoTextReadsItsRowsTexts(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issueKey, artifactID, askID := seedUnreadableAsk(t, handler, "A version holding no text")
	if _, err := database.Pool.Exec(t.Context(),
		`update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("leave the document's versions holding no text: %v", err)
	}
	cut := databaseCut(t, database)

	requireRowTree(t, treesRequest(t, handler, withAsOf(t, "/api/v1/asks/"+askID, cut), true), "ask.question_tree", unreadableAskQuestion)
	list := treesRequest(t, handler, withAsOf(t, "/api/v1/issues/"+issueKey+"/asks?state=all", cut), true)
	requireRowTree(t, list, listedAt(t, list, askID)+".question_tree", unreadableAskQuestion)
}
