package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAThreadReadItsReaderLeavesGivesItsConnectionBack: a reader goes while the read of its thread
// waits on the thread's attempts, a statement its connection has prepared before, so that it fails
// with no column named. The read ends and the pool has its connection back, over a real server,
// whose handler's panic would end the request and leave the statement's rows open.
//
// Production change that fails it: the scan of the thread's side rows reading a failed statement's
// columns as if it had any.
func TestAThreadReadItsReaderLeavesGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	comment := createReferenceAPIComment(t, handler, issue.Key, "The thread its reader leaves.")
	server := httptest.NewServer(handler)
	defer server.Close()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the attempts: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	path := "/api/v1/comments/" + comment.ID
	if read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("the read that prepares the statement answered %d %s, want 200", read.Code, read.Body.String())
	}
	if _, err := holder.Exec(t.Context(), "lock table comment_deliveries in access exclusive mode"); err != nil {
		t.Fatalf("hold the attempts: %v", err)
	}
	before := database.Pool.Stat().AcquiredConns()

	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatalf("make the read: %v", err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	left := make(chan struct{})
	go func() {
		defer close(left)
		if response, err := server.Client().Do(request); err == nil {
			response.Body.Close()
			t.Errorf("the read answered %d, want its reader gone", response.StatusCode)
		}
	}()
	awaitLockWaiters(t, database, 1)
	leave()
	testwait.Receive(t, "the reader to leave", left)
	testwait.Until(t, "the pool to have back the connection of the read whose reader left", func() (int32, bool) {
		acquired := database.Pool.Stat().AcquiredConns()
		return acquired, acquired <= before
	})
}
