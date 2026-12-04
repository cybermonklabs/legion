package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// removeWithTheHook sends POST /api/v1/artifacts/{id}/_test/remove as alice, who made the artifact.
func removeWithTheHook(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/remove", nil, "alice")
}

// assertRemovedWhole fails unless the artifact went as a removal takes one: no artifact row and no
// row of the catalogue naming it (assertNoRowNamesTheDocument), one artifact.removed event on its
// issue carrying it, and its node stated gone under that event.
func assertRemovedWhole(t *testing.T, handler http.Handler, database *store.Store, issueKey string, artifact model.Artifact) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists(select 1 from artifacts where id = $1)`, artifact.ID).Scan(&held); err != nil {
		t.Fatalf("read the artifact row of %s: %v", artifact.Slug, err)
	}
	if held {
		t.Fatalf("the artifact row of %s is still there after the removal", artifact.Slug)
	}
	if read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID, nil, "alice"); read.Code != http.StatusNotFound ||
		decodeBody[refusedWrite](t, read).Code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("the read of the removed %s: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", artifact.Slug, read.Code, read.Body.String())
	}
	assertNoRowNamesTheDocument(t, database, artifact.ID)

	removals := 0
	for _, event := range issueEvents(t, handler, issueKey) {
		if event.Type != "artifact.removed" {
			continue
		}
		var payload removedEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the artifact.removed payload %s: %v", event.Payload, err)
		}
		if payload.Artifact.ID == artifact.ID {
			removals++
		}
	}
	if removals != 1 {
		t.Fatalf("%s holds %d artifact.removed events of %s, want one", issueKey, removals, artifact.Slug)
	}
	requireDocumentNode(t, database, artifact.RefKey, graphstore.StateGone, artifactEvent(t, database, "artifact.removed", artifact.ID))
}

// requireBlockNodesGone fails unless every block node of blocks, a removed document's as they
// stood before the removal, is gone, and each of them that was live then is caused by the
// removal's event and states gone as its newest state, under that event and by alice, who
// removed the document.
func requireBlockNodesGone(t *testing.T, database *store.Store, blocks []graphstore.Node, event int64) {
	t.Helper()
	ctx := context.Background()
	for _, block := range blocks {
		node, held, err := graphstore.ReadNode(ctx, database.Pool, refs.BlockNodeKind, block.ID)
		if err != nil || !held {
			t.Fatalf("the store holds no node of block %s (held %t, %v)", block.ID, held, err)
		}
		if node.State != graphstore.StateGone {
			t.Errorf("block %s of the removed document is %s, want gone", block.ID, node.State)
		}
		if block.State != graphstore.StateLive {
			continue
		}
		if node.SourceEvent != event {
			t.Errorf("block %s is caused by event %d, want the removal's %d", block.ID, node.SourceEvent, event)
		}
		history, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, block.ID, graphstore.AttributeState)
		if err != nil || len(history) == 0 {
			t.Fatalf("read the state history of block %s: %d tuple(s), %v", block.ID, len(history), err)
		}
		if newest := history[len(history)-1]; newest.ToID != graphstore.StateGone || newest.SourceEvent != event || newest.Who.ID != "alice" {
			t.Errorf("the newest state tuple of block %s is %+v, want gone under the removal's event %d, stated by alice", block.ID, newest, event)
		}
	}
}

// blockMentions is every mention the store states now out of the block nodes at addresses.
func blockMentions(t *testing.T, database *store.Store, addresses []string) []graphstore.Tuple {
	t.Helper()
	var mentions []graphstore.Tuple
	for _, address := range addresses {
		current, err := graphstore.CurrentOut(context.Background(), database.Pool, refs.BlockNodeKind, address, []string{"mentions"})
		if err != nil {
			t.Fatalf("read the mentions out of block %s: %v", address, err)
		}
		mentions = append(mentions, current...)
	}
	return mentions
}

// citedIssueBacklinks is how many backlinks the issue key counts as alice reads them, the count
// of graph_edges' arms into it (refs.BacklinkCounts).
func citedIssueBacklinks(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	counts, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, "issue", []string{key}, nil)
	if err != nil {
		t.Fatalf("count the backlinks of %s: %v", key, err)
	}
	return counts[key]
}

// The test hook POST /api/v1/artifacts/{id}/_test/remove runs DELETE's removal without its
// untouched tests, for what a browser test uploads in every run of a timed act. A document that
// holds written versions and a picture, which DELETE refuses, each go whole: 204 and no body, no
// artifact row and no row of the catalogue naming it, artifact.removed on the issue, and the
// artifact's node stated gone under that event. The written document's blocks go with it: each
// block node the store held live is stated gone under the same event, by the person who removed
// it, and states no link any more, so the issue its passage cited, which counted that link while
// the document stood, counts after the removal what it counted before the document cited it. The
// removal's own refusals still hold - the issue's spec, a project's document and an artifact of an
// agent's conversation - and without DISPATCH_TEST_HOOKS the route is not mounted: 404, and the
// artifact stays.
func TestTheRemovalHookRemovesAWrittenDocumentAndAPictureWhole(t *testing.T) {
	t.Parallel()
	// The settlement is held back past the run (pastTheRun), so the written document's second
	// version is the one this test settles, at once through the server's own settlement
	// (settleDocumentNow), and no settlement of the server's own runs beside it.
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, settle: pastTheRun})
	spec := createInteractionIssue(t, handler, "TEST", "A spec of its own", "# Spec\n\nA passage.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}

	t.Run("a document with a written version goes whole", func(t *testing.T) {
		issue := titleIssue(t, handler, "A document a test wrote in")
		cited := titleIssue(t, handler, "An issue the notes cite")
		// What the cited issue counts before the document cites it: its own spec's attachment.
		uncited := citedIssueBacklinks(t, database, cited.Key)
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Written notes",
			"# Notes\n\nA passage citing dispatch://"+cited.Key+".\n").Artifact
		// The document is written in and settled: a second version holding words, and the
		// stored updates it settled. The settlement appends the version's event and what its block
		// index stated under it, as every version a person writes does.
		if _, err := replaceDocumentText(database, deps.Docs, document.ID,
			"# Notes\n\nA passage, written again, citing dispatch://"+cited.Key+".\n", alice); err != nil {
			t.Fatalf("write in the document: %v", err)
		}
		settleDocumentNow(t, deps.Docs.(*docs.Service), database, document.ID)
		if versions := readDocument(t, handler, document.ID).Versions; len(versions) != 2 {
			t.Fatalf("the written document holds %d versions, want 2", len(versions))
		}
		// Its heading and its passage are block nodes of the store, live, and the passage's
		// mention of the cited issue is a link out of a block, which that issue's count counts.
		blocks := blockNodesOfDocument(t, database, document.ID)
		var live []string
		for _, block := range blocks {
			if block.State == graphstore.StateLive {
				live = append(live, block.ID)
			}
		}
		if len(live) < 2 {
			t.Fatalf("the written document holds live block nodes %v, want its heading and its passage", live)
		}
		if mentions := blockMentions(t, database, live); len(mentions) != 1 || mentions[0].ToID != cited.Key {
			t.Fatalf("the written document's blocks state the mentions %+v, want the one of %s", mentions, cited.Key)
		}
		if counted := citedIssueBacklinks(t, database, cited.Key); counted != uncited+1 {
			t.Fatalf("%s counts %d backlink(s) while the written document cites it, want %d: the ones it counted before and the passage's",
				cited.Key, counted, uncited+1)
		}
		assertRemovalRefused(t, handler, "the written document", document,
			http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", notUntouchedSentence(document, "it holds writing"))

		if response := removeWithTheHook(t, handler, document.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the hook's removal of the written document: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
		}
		assertRemovedWhole(t, handler, database, issue.Key, document)
		removed := artifactEvent(t, database, "artifact.removed", document.ID)
		requireBlockNodesGone(t, database, blocks, removed)
		if mentions := blockMentions(t, database, live); len(mentions) != 0 {
			t.Errorf("the removed document's blocks still state the mentions %+v, want none", mentions)
		}
		if counted := citedIssueBacklinks(t, database, cited.Key); counted != uncited {
			t.Errorf("%s counts %d backlink(s) after the document citing it was removed, want the %d it counted before the document cited it",
				cited.Key, counted, uncited)
		}
	})

	t.Run("an uploaded picture goes whole", func(t *testing.T) {
		issue := titleIssue(t, handler, "A picture a test uploaded")
		picture := uploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
		assertRemovalRefused(t, handler, "the picture", picture,
			http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", notUntouchedSentence(picture, "it is a "+picture.Kind+" and not a document"))

		if response := removeWithTheHook(t, handler, picture.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the hook's removal of the picture: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
		}
		assertRemovedWhole(t, handler, database, issue.Key, picture)
	})

	t.Run("what the removal cannot take is still refused", func(t *testing.T) {
		specDocument := readDocument(t, handler, spec.PrimaryArtifactID)
		project := createProjectDocument(t, handler, "TEST", "A project runbook", "# Runbook\n")
		uploaded := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "shot.png"},
			"shot.png", "image/png", pngBytes("pixels"), "alice")
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload to the agent's conversation: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		conversation := decodeBody[uploadedArtifact](t, uploaded).Artifact
		for _, refused := range []struct {
			what     string
			artifact model.Artifact
			status   int
			code     string
			sentence string
		}{
			{
				what: "the issue's spec", artifact: specDocument,
				status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED",
				sentence: notUntouchedSentence(specDocument, "it is the issue's spec"),
			},
			{
				what: "a project's document", artifact: project,
				status: http.StatusBadRequest, code: "ARTIFACT_PROJECT_DOCUMENT",
				sentence: fmt.Sprintf("artifact %s (%s) belongs to project %s; a project's document is not removed",
					project.Slug, project.Name, project.Project),
			},
			{
				what: "an artifact of an agent's conversation", artifact: conversation,
				status: http.StatusBadRequest, code: "ARTIFACT_AGENT_OWNED",
				sentence: fmt.Sprintf("artifact %s (%s) belongs to agent %s's conversation; an artifact of a conversation is not removed",
					conversation.Slug, conversation.Name, agentSession),
			},
		} {
			response := removeWithTheHook(t, handler, refused.artifact.ID)
			refusal := decodeBody[refusedWrite](t, response)
			if response.Code != refused.status || refusal.Code != refused.code || refusal.Error != refused.sentence {
				t.Errorf("the hook's removal of %s: status=%d body=%s, want %d %s %q",
					refused.what, response.Code, response.Body.String(), refused.status, refused.code, refused.sentence)
			}
			var held bool
			if err := database.Pool.QueryRow(context.Background(),
				`select exists(select 1 from artifacts where id = $1)`, refused.artifact.ID).Scan(&held); err != nil || !held {
				t.Errorf("%s after the refusal: held %t (%v), want its row still there", refused.what, held, err)
			}
		}
	})

	t.Run("without the test hooks the route is not mounted", func(t *testing.T) {
		t.Parallel()
		bare, _, _ := newTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, bare, "TEST", "A server with no test hooks", "# Spec\n")
		picture := uploadImage(t, bare, issue.Key, "diagram.png", "pixels").Artifact
		if response := removeWithTheHook(t, bare, picture.ID); response.Code != http.StatusNotFound {
			t.Fatalf("the hook without DISPATCH_TEST_HOOKS: status=%d body=%s, want 404", response.Code, response.Body.String())
		}
		if held := readDocument(t, bare, picture.ID); held.ID != picture.ID {
			t.Fatalf("the picture after the unmounted hook = %#v, want %s", held, picture.ID)
		}
	})
}
