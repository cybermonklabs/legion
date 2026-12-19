package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// A keyed write - every write the `dispatch` command sends - runs its handler on a context the
// keyed layer detaches from the request and bounds by its own run limit (keyedWrites:
// context.WithoutCancel of the request, then a deadline of ten minutes). Under the role rule that
// run is the caller's write, whatever the shape of its context, so it keeps the caller's mark and
// its wait for its owner's lock ends at the caller's write-request bound, from its request's
// arrival, and not at that run limit or when the lock's holder lets the lock go: the edit is
// answered 503 DOC_SERVICE_UNAVAILABLE while the lock is still held, nothing changes, and the key,
// which keeps no 5xx, takes the same edit again once the lock is free.
//
// The edit route runs behind the keyed layer on the request's context marked near its bound
// (docs.CallerRequestSinceForTest), where routeContext would mark it begun now. The server's keyed
// run limit is set to runLimit (requestKeyRunLimit), well past left, so the one WARN line the
// refusal writes (boundEndedLines) tells the write-request bound from the run's limit, and the
// test fails as soon as the run's limit ends the wait rather than at go test's deadline.
func TestAKeyedWriteThatWaitsOnItsOwnersLockIsAnsweredAtTheWriteRequestBound(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	const runLimit = 30 * time.Second
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	served.requestKeyRunLimit = runLimit
	issueKey, artifactID := seedCancelledWriteIssue(t, handler, served)
	before := databaseFingerprint(t, database)

	const left = 5 * time.Second
	request, endRequest := context.WithCancel(context.Background())
	defer endRequest()
	keyed := http.NewServeMux()
	for _, route := range served.routes() {
		if route.Method+" "+route.Pattern == editRoute {
			inner := served.keyedWrites(route, route.Handler)
			keyed.HandleFunc(editRoute, compressAnswers(func(w http.ResponseWriter, r *http.Request) {
				marked := docs.CallerRequestSinceForTest(poolguard.WithTransactionTracking(r.Context()), docs.WriteRequestBound-left)
				inner(w, r.WithContext(marked))
			}))
		}
	}

	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding the issue's owner lock: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := store.LockOwner(context.Background(), holder, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	const key = "keyed-edit-behind-the-owner-lock"
	edit := editRequest(t, artifactID).WithContext(request)
	edit.Header.Set(contracts.IdempotencyKeyHeader, key)
	responses := make(chan *httptest.ResponseRecorder, 1)
	logged := captureDebugLog(t)
	marking := time.Now()
	go func() {
		recorder := httptest.NewRecorder()
		keyed.ServeHTTP(recorder, edit)
		responses <- recorder
	}()
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the keyed edit", responses); answered {
		t.Fatalf("the keyed edit was answered %d %s before it waited on the issue's owner lock", early.Code, early.Body.String())
	}
	response := testwait.Receive(t, "the keyed edit's answer while the issue's owner lock is still held", responses)
	since := time.Since(marking)
	if request.Err() != nil {
		t.Fatalf("the request ended (%v): the refusal must be the server's own bound", request.Err())
	}
	requireDocServiceUnavailable(t, "a keyed write that waited on its owner's lock past its write-request bound", response)
	if since < left {
		t.Fatalf("the keyed edit was answered %s after its request was marked, before the %s of its write-request bound left then: something other than that bound ended its wait", since, left)
	}
	if warned := boundEndedLines(logged); len(warned) != 1 || !strings.Contains(warned[0], fmt.Sprintf(" bound=%q", callWriteBound)) {
		t.Errorf("logged %q, want one WARN line naming %q: the keyed run's limit (%q, %s here) must not be what ended the wait", warned, callWriteBound, callKeyedRunLimit, runLimit)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of the issue's owner lock: %v", err)
	}
	assertUnchanged(t, "a keyed write that waited on its owner's lock past its write-request bound", before, databaseFingerprint(t, database))

	retry := editRequest(t, artifactID)
	retry.Header.Set(contracts.IdempotencyKeyHeader, key)
	answered := httptest.NewRecorder()
	handler.ServeHTTP(answered, retry)
	if answered.Code != http.StatusOK {
		t.Fatalf("the keyed edit again under its key answered %d %s, want 200: the key keeps no 5xx", answered.Code, answered.Body.String())
	}
	requireEditedOnce(t, handler, artifactID)
}
