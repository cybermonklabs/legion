package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAThreadReadItsReaderLeavesGivesItsConnectionBack: a reader goes while the read of its thread
// waits on the thread's attempts, a statement the connection has prepared before, so that it fails
// with no column named. The server's pool holds one connection, and the next read is answered on
// it. The server is a real one, which ends a request whose handler panics and goes on.
//
// Production change that fails it: the scan of the thread's side rows reading a failed statement's
// columns as if it had any.
func TestAThreadReadItsReaderLeavesGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writer, _, _ := newTestServer(t, testServerOptions{store: database, settle: pastTheRun})
	createReferenceAPIProject(t, writer, "CORE")
	comment := createReferenceAPIComment(t, writer, createReferenceAPIIssue(t, writer, "CORE").Key, "The thread its reader leaves.")
	single := storetest.SentStore(t, database, new(storetest.SentStatements), storetest.SentStoreWithMaxConns(1))
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: single, settle: pastTheRun, noCompactionQueue: true})
	testwait.Receive(t, "the one-connection server's boot mark", served.bootMark)
	server := httptest.NewServer(handler)
	defer server.Close()
	path := "/api/v1/comments/" + comment.ID
	if read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("the read that prepares the statement answered %d %s, want 200", read.Code, read.Body.String())
	}

	release := holdLock(t, database, "lock table comment_deliveries in access exclusive mode")
	defer release()
	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	request := newDispatchRequest(t, http.MethodGet, server.URL+path, nil, "alice").WithContext(ctx)
	request.RequestURI = ""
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
	release()
	testwait.Until(t, "the server's one connection to come back from the read whose reader left", func() (int32, bool) {
		acquired := single.Pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	if read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); read.Code != http.StatusOK {
		t.Errorf("the next read answered %d %s, want 200", read.Code, read.Body.String())
	}
}
