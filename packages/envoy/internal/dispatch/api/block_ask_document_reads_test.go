package api

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// On a build that creates math, whose documents read math by their stamp so a read of a block ask
// reads its document, a block ask whose document's fold panics, a fault of the document's history
// and neither the store's nor a room's, reads its row's texts on the ask and the issue's ask list
// rather than failing them, as a server that reads no document for them does; and so does a block
// ask whose document's store does not answer, since a failed read of a block ask's sources draws
// its rows' texts and fails no read whose request still stands (drawsFromRows).
func TestABlockAskWhoseDocumentFoldPanicsReadsItsRowsTexts(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issueKey, _, askID := seedUnreadableAsk(t, handler, "A fold that panics")

	for _, fault := range []struct {
		name  string
		loads faultyDocumentLoads
	}{
		{"a fold that panics", faultyDocumentLoads{VersionedStore: docs.NewPgVersioned(database), foldPanics: true}},
		{"a store that refuses the document", faultyDocumentLoads{VersionedStore: docs.NewPgVersioned(database), stampFails: true}},
	} {
		t.Run(fault.name, func(t *testing.T) {
			reading := readingServer(t, database, fault.loads, nil)
			requireRowTree(t, treesRequest(t, reading, "/api/v1/asks/"+askID, true), "ask.question_tree", unreadableAskQuestion)
			list := treesRequest(t, reading, "/api/v1/issues/"+issueKey+"/asks?state=all", true)
			requireRowTree(t, list, listedAt(t, list, askID)+".question_tree", unreadableAskQuestion)
		})
	}
}

// A block ask read at a cut whose version of its document is stamped to read math, so the read
// reads it, and holds no text, no markdown, no bytes and no hash, reads its row's texts rather than
// failing on that version.
func TestABlockAskAtACutWhoseVersionHoldsNoTextReadsItsRowsTexts(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	issueKey, artifactID, askID := seedUnreadableAsk(t, handler, "A version holding no text")
	awaitSettled(t, database, artifactID)
	stampReadsMath(t, database, artifactID)
	if _, err := database.Pool.Exec(t.Context(),
		`update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("leave the document's versions holding no text: %v", err)
	}
	cut := databaseCut(t, database)

	requireRowTree(t, treesRequest(t, handler, withAsOf(t, "/api/v1/asks/"+askID, cut), true), "ask.question_tree", unreadableAskQuestion)
	list := treesRequest(t, handler, withAsOf(t, "/api/v1/issues/"+issueKey+"/asks?state=all", cut), true)
	requireRowTree(t, list, listedAt(t, list, askID)+".question_tree", unreadableAskQuestion)
}
