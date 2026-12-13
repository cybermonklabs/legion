package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// durableTreeHookPaths are the durable-tree hook's two paths for artifactID: its /api/v1
// declaration and the /api/v2/_test path the router serves it at too.
func durableTreeHookPaths(artifactID string) []string {
	return []string{"/api/v1/artifacts/" + artifactID + "/_test/durable-tree", "/api/v2/_test/artifacts/" + artifactID + "/durable-tree"}
}

// newDurableTreeServer serves the API, with its test hooks mounted where testHooks says, over a
// document service with its own test hooks on and a socket a browser peer can join.
func newDurableTreeServer(t *testing.T, testHooks bool) (http.Handler, *docs.Service, *store.Store) {
	t.Helper()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, Identity: headerIdentity(database), TestHooks: true})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	}, func(input *DepsInput) { input.TestHooksEnabled = testHooks })
	return handler, documentService, database
}

// The durable-tree hook answers the document as its stored updates rebuild it, never the tree a
// room holds in memory: an edit the room took whose append waits on the document's lock is in the
// room and not in the answer. Beside the tree it names how many browsers this process has
// connected to the document and whether a room of it is resident: none before the browser joins,
// one and a resident room after.
func TestTheDurableTreeHookReadsTheStoredUpdatesNotTheRoom(t *testing.T) {
	t.Parallel()
	handler, documentService, database := newDurableTreeServer(t, true)
	artifactID := createInteractionIssue(t, handler, "DURA", "Durable tree", "Stored text.\n").PrimaryArtifactID
	for _, path := range durableTreeHookPaths(artifactID) {
		requireDurableTree(t, handler, path, "Stored text.\n", 0, false)
	}

	peer := connectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.close)
	peer.barrier(t)
	holdDocumentAppends(t, database, artifactID)
	peer.appendParagraph(t, "Held in the room.")
	peer.barrier(t)
	for _, path := range durableTreeHookPaths(artifactID) {
		requireDurableTree(t, handler, path, "Stored text.\n", 1, true)
	}
}

// holdDocumentAppends takes artifactID's document lock, which every append of a room's update
// waits for, on a transaction of its own until the test's cleanups run, ahead of the document
// service's shutdown.
func holdDocumentAppends(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("take the document's lock: %v", err)
	}
}

// requireDurableTree reads path and fails t unless it answers the tree markdown renders as, from
// stored updates, with connections and resident as given.
func requireDurableTree(t *testing.T, handler http.Handler, path, markdown string, connections int, resident bool) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", path, response.Code, response.Body.String())
	}
	answer := decodeBody[durableTreeAnswer](t, response)
	tree, err := pmdoc.FromJSON(answer.Tree)
	if err != nil {
		t.Fatalf("%s answered the tree %s, which does not decode: %v", path, answer.Tree, err)
	}
	rendered, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the tree %s answered: %v", path, err)
	}
	if rendered != markdown || answer.Connections != connections || answer.Resident != resident || answer.Source != "stored updates" {
		t.Errorf("%s = tree %q, connections %d, resident %t, source %q; want tree %q, connections %d, resident %t, source \"stored updates\"",
			path, rendered, answer.Connections, answer.Resident, answer.Source, markdown, connections, resident)
	}
}

// The hook reads a document as its caller may: an id that names no document is not found, and a
// request with no credential is refused, at both paths.
func TestTheDurableTreeHookReadsOnlyADocumentTheCallerMayRead(t *testing.T) {
	t.Parallel()
	handler, _, _ := newDurableTreeServer(t, true)
	artifactID := createInteractionIssue(t, handler, "DURB", "Durable tree reads", "Stored text.\n").PrimaryArtifactID
	for _, path := range durableTreeHookPaths(uuid.NewString()) {
		if response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("%s naming no document = %d %s, want 404", path, response.Code, response.Body.String())
		}
	}
	for _, path := range durableTreeHookPaths(artifactID) {
		if response := dispatchRequest(t, handler, http.MethodGet, path, nil, ""); response.Code != http.StatusUnauthorized {
			t.Errorf("%s with no credential = %d %s, want 401", path, response.Code, response.Body.String())
		}
	}
}

// A server without test hooks mounts neither path, whatever its document service holds.
func TestTheDurableTreeHookIsAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler, _, _ := newDurableTreeServer(t, false)
	artifactID := createInteractionIssue(t, handler, "DURC", "Durable tree off", "Stored text.\n").PrimaryArtifactID
	for _, path := range durableTreeHookPaths(artifactID) {
		if response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("%s without test hooks = %d %s, want 404", path, response.Code, response.Body.String())
		}
	}
}

// A server whose test hooks are on over a document service built without them answers 404
// TEST_HOOKS_OFF at both paths, and reads nothing to say so: an id that names no document gets the
// same answer as a document, where reading the artifact first would answer ARTIFACT_NOT_FOUND.
func TestTheDurableTreeHookAnswersTestHooksOffForAServiceWithoutThem(t *testing.T) {
	t.Parallel()
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService := docs.New(docs.Deps{Store: database, Settle: time.Hour, Identity: headerIdentity(database)})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	}, func(input *DepsInput) { input.TestHooksEnabled = true })
	artifactID := createInteractionIssue(t, handler, "DURD", "Durable tree without service hooks", "Stored text.\n").PrimaryArtifactID
	for _, id := range []string{artifactID, uuid.NewString()} {
		for _, path := range durableTreeHookPaths(id) {
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusNotFound || body.Code != "TEST_HOOKS_OFF" {
				t.Errorf("%s = %d %+v, want 404 TEST_HOOKS_OFF", path, response.Code, body)
			}
		}
	}
}
