package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAThreadReadItsReaderLeavesGivesItsConnectionBack fails when the scan of a thread's attempts
// and mentions takes a failed statement to have columns. A statement that its connection has
// prepared before fails with no column named, so such a scan panics and leaves the rows open.
// net/http ends that request and serves on, so only the pool shows the loss: hence a real server
// over a pool of one connection. The lock is held until the connection is back, so nothing but the
// reader's leaving ends the statement.
func TestAThreadReadItsReaderLeavesGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writer, _, _ := newTestServer(t, testServerOptions{store: database, settle: pastTheRun})
	createReferenceAPIProject(t, writer, "CORE")
	comment := createReferenceAPIComment(t, writer, createReferenceAPIIssue(t, writer, "CORE").Key, "The thread its reader leaves.")
	single := storetest.SingleConnection(t, database)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: single, settle: pastTheRun, noCompactionQueue: true})
	testwait.Receive(t, "the one-connection server's boot mark", served.bootMark)
	server := httptest.NewServer(handler)
	defer server.Close()
	path := "/api/v1/comments/" + comment.ID
	if read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); read.Code != http.StatusOK {
		t.Fatalf("the read that prepares the statement answered %d %s, want 200", read.Code, read.Body.String())
	}

	var backend uint32
	if err := served.deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Open: true}), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("read the one connection's backend: %v", err)
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the holding transaction: %v", err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `lock table comment_deliveries in access exclusive mode`); err != nil {
		t.Fatalf("lock the deliveries: %v", err)
	}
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
	if _, early := storetest.WaitForQueuedBehind(t, holder, backend, left); early {
		t.Fatal("the read ended before it waited for the lock")
	}
	leave()
	testwait.Receive(t, "the reader to leave", left)
	testwait.Until(t, "the server's one connection to come back from the read whose reader left", func() (int32, bool) {
		acquired := served.deps.Store.Pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); read.Code != http.StatusOK {
		t.Errorf("the next read answered %d %s, want 200", read.Code, read.Body.String())
	}
}
