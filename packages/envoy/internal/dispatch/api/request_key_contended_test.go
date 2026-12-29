package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAContendedStatusWriteRunsAgainUnderItsKey sends the status write of
// TestStatusWriteRefusesAParentThatMovesAtEveryAttempt under an Idempotency-Key. Its parent moves at
// every lock attempt, so it is refused with 409 PARENT_CONTENDED and applies nothing. That refusal
// asks the caller to read the issue and retry, and the Legion daemon retries under the same key, so
// the retry under that key, once the parent stands still, must run again and apply rather than be
// answered with the stored refusal.
func TestAContendedStatusWriteRunsAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 4)
	first, second, third, child := keys[0], keys[1], keys[2], keys[3]
	requireOwnerLockOrder(t, database, first, second, third, child)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update issues set parent_key = $1 where key = $2`, first, child); err != nil {
		t.Fatal(err)
	}
	childGate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer childGate.Rollback(ctx)
	if err := store.LockOwner(ctx, childGate, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	idempotencyKey := "contended-" + child
	write := func() *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, "alice", idempotencyKey)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- write() }()
	waitForDatabaseLocks(t, childGate, 1)
	parentGate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer parentGate.Rollback(ctx)
	if err := store.LockOwner(ctx, parentGate, store.IssueOwner(second)); err != nil {
		t.Fatal(err)
	}
	if _, err := childGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, second, child); err != nil {
		t.Fatal(err)
	}
	if err := childGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForDatabaseLocks(t, parentGate, 1)
	if _, err := parentGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, third, child); err != nil {
		t.Fatal(err)
	}
	if err := parentGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refused := awaitResponse(t, responses)
	if refused.Code != http.StatusConflict || refusalCode(refused.Body.Bytes()) != apicode.ParentContended.V1Name() || replayed(refused) {
		t.Fatalf("a keyed status write whose parent moved at every attempt: HTTP %d replayed=%v %s, want 409 PARENT_CONTENDED",
			refused.Code, replayed(refused), refused.Body)
	}
	retried := write()
	if retried.Code != http.StatusOK || replayed(retried) {
		t.Fatalf("the retry under the same key once the parent stood still: HTTP %d replayed=%v %s, want the write run again",
			retried.Code, replayed(retried), retried.Body)
	}
	issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice"))
	if issue.Status != "todo" || issue.Parent == nil || *issue.Parent != third {
		t.Fatalf("after the retry %s stands %s under %v, want todo under %s", child, issue.Status, issue.Parent, third)
	}
}

// TestAnIssueChangedRefusalIsStillKeptUnderItsKey is the pair of the retries that run again: only
// PARENT_CONTENDED and RANK_CONTENDED are left out of a key's store. A 409 ISSUE_CHANGED under a key is answered again
// from the stored copy and marked replayed.
func TestAnIssueChangedRefusalIsStillKeptUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	key := createListedIssues(t, handler, "CORE", 1)[0]
	if moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels_add": []string{"seen"}}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("move %s past its first sequence: HTTP %d %s", key, moved.Code, moved.Body)
	}
	stale := func() *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"labels_add": []string{"probe"}, "expected_sequence": 1}, "alice", "stale-"+key)
	}
	first := stale()
	if first.Code != http.StatusConflict || refusalCode(first.Body.Bytes()) != apicode.IssueChanged.V1Name() || replayed(first) {
		t.Fatalf("a stale keyed write to %s: HTTP %d replayed=%v %s, want 409 ISSUE_CHANGED run fresh",
			key, first.Code, replayed(first), first.Body)
	}
	again := stale()
	if again.Code != http.StatusConflict || refusalCode(again.Body.Bytes()) != apicode.IssueChanged.V1Name() || !replayed(again) {
		t.Fatalf("the same stale write to %s under the same key: HTTP %d replayed=%v %s, want the stored 409 ISSUE_CHANGED",
			key, again.Code, replayed(again), again.Body)
	}
}
