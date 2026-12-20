package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A batch of the issue spec passes holds the owner of each issue it writes, as every writer of the
// issue does (store.TryLockOwners in the batch's transaction). A PATCH of an issue a batch holds
// waits at its own hold, before its transaction begins: while the batch's stand-in holds the owner
// 6 s, past a transaction's bound, the PATCH keeps no transaction open five seconds or more, and it
// writes once the owner is free.
func TestAPatchWaitsForAPassBatchsOwnerHoldOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "PHLD", "Before the batch", "A spec.\n")
	callStore, pid := oneConnectionStore(t, deps)
	callDeps := deps
	callDeps.Store = callStore
	callHandler := http.NewServeMux()
	testcleanup.Add(t, Register(callHandler, t.Context(), callDeps).Wait)
	ctx := context.Background()
	batch, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the batch's stand-in: %v", err)
	}
	defer batch.Rollback(ctx)
	// Work the create leaves behind its answer can hold the issue's owner for a moment, so the
	// stand-in tries again, as a batch tries a held owner again at a later step.
	refused := false
	testwait.Until(t, "the batch's stand-in to take "+issue.Key+"'s owner", func() ([]store.Owner, bool) {
		taken, err := store.TryLockOwners(ctx, batch, store.IssueOwner(issue.Key))
		if err != nil {
			t.Fatalf("hold %s's owner as a batch does: %v", issue.Key, err)
		}
		if len(taken) == 0 && !refused {
			refused = true
			t.Logf("%s's owner refused the stand-in; its advisory lock is held by %v", issue.Key, readIssueOwnerLockHolder(t, database, issue.Key))
		}
		return taken, len(taken) == 1
	})
	stop := sampleTransactionAge(t, database, pid)
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"title": "After the batch"}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, batch, pid, answered); early {
		t.Fatalf("the PATCH answered %d before it queued behind the batch's hold: %s", response.Code, response.Body.String())
	}
	testwait.Span(t, meaningHoldPast, "the batch's stand-in holds the issue's owner this long, past a transaction's bound, the stimulus the PATCH's transactions are measured against; nothing of the PATCH shows the hold has lasted it")
	if err := batch.Rollback(ctx); err != nil {
		t.Fatalf("release the owner: %v", err)
	}
	response := testwait.Receive(t, "the PATCH once the owner is free", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the PATCH answered %d: %s", response.Code, response.Body.String())
	}
	if oldest := stop(); oldest >= 5*time.Second {
		t.Fatalf("the PATCH's transaction stayed open %s while the batch held the owner %s, want under 5 s", oldest, meaningHoldPast)
	} else {
		t.Logf("the PATCH's longest transaction was open %s while the batch held the owner %s", oldest, meaningHoldPast)
	}
}
