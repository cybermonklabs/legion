package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// blockIndexPassPath is the block-index pass hook at its /api/v1 path.
const blockIndexPassPath = "/api/v1/artifacts/_test/block-index-pass"

// The block-index pass hook answers once a pass of the process's block-index loop has run that
// began after the call, so a document version that owes its blocks when the hook is called holds
// them when it answers, read at once and waited for by nothing: the loop's own next tick is
// docs.BlockIndexReconcileInterval (30 s) away. The first call waits out the loop's tick at start,
// so the second is the one the debt is written before. A process that runs no block-index loop
// answers 500 TEST_HOOK_FAILED at once, rather than holding the call to the hook's timeout.
//
// The control is a hook that answers 200 without waking the loop: the read after the second call
// then finds the version still owed.
func TestTheBlockIndexPassHookIndexesADocumentOwedItsBlocks(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "PASS", "A spec the block index owes", "One paragraph of the spec.")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	latest := latestVersion(t, database, issue.PrimaryArtifactID).Number

	refused := dispatchRequest(t, handler, http.MethodPost, blockIndexPassPath, nil, "alice")
	if refused.Code != http.StatusInternalServerError || !strings.Contains(refused.Body.String(), "TEST_HOOK_FAILED") {
		t.Fatalf("the hook with no block-index loop running: status=%d body=%s, want 500 TEST_HOOK_FAILED", refused.Code, refused.Body.String())
	}

	leases := storetest.Leases(t, database.Pool)
	loopCtx, stopLoop := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		deps.Docs.(*docs.Service).RunBlockIndexReconciliation(loopCtx, leases)
	}()
	t.Cleanup(func() {
		stopLoop()
		testwait.Receive(t, "the block-index loop to return after cancellation", loopDone)
	})
	pass := func(when string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, blockIndexPassPath, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the block-index pass hook %s: status=%d body=%s, want 200", when, response.Code, response.Body.String())
		}
	}
	pass("after the loop's start")

	// What migration 0121 wrote of every document: owed its block index.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into document_block_versions (artifact_id) values ($1)
		on conflict (artifact_id) do update set version = null
	`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("owe the spec its block index: %v", err)
	}
	pass("with the spec owed its block index")
	requireIndexedAt(t, database, issue.PrimaryArtifactID, latest)
}

// The block-index pass hook is a test hook: a server without Deps.TestHooksEnabled mounts it at
// neither its /api/v1 path nor its /api/v2/_test path.
func TestTheBlockIndexPassHookIsGatedByTestHooksEnabled(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, path := range []string{blockIndexPassPath, testHookV2Pattern(blockIndexPassPath)} {
		if response := dispatchRequest(t, handler, http.MethodPost, path, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("POST %s without TestHooksEnabled: status=%d, want %d", path, response.Code, http.StatusNotFound)
		}
	}
}
