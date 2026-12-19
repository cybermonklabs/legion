package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rebuild route is a POST, so the write limit stands in front of it as in front of every
// route that is not a GET (routeHandler, holdWriteLimit): with every slot of the limit held, a
// rebuild is answered 503 SERVICE_BUSY at its entry, before it resolves its document or opens
// anything, and the document's history is as it was. Once the slots are given back the same
// rebuild reaches the document service, which refuses a history that loads 409 DOCUMENT_LOADS.
//
// The entry is told from the transaction by what the request reached before its answer, not by
// how long it took. A route mounted outside the limit resolves its artifact first and opens its
// transaction (server.begin) only then, so a rebuild of an id that names no artifact would be
// answered that artifact's 404, whatever the slots; the entry refuses it 503 SERVICE_BUSY before
// it reads anything.
func TestARebuildIsShedAtItsEntryWhileEveryWriteSlotIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	documentService := deps.Docs.(*docs.Service)
	artifact := createEvictedDocument(t, handler, documentService)
	updates := func() int { return storedUpdateCount(t, database, artifact.ID) }
	before := updates()
	slots := served.writes.semaphore()
	if !slots.TryAcquire(apiWriteLimit) {
		t.Fatalf("the limit had fewer than its %d slots free before the test took them", apiWriteLimit)
	}
	release := sync.OnceFunc(func() { slots.Release(apiWriteLimit) })
	testcleanup.Add(t, release)

	// A rebuild met by the limit only at its transaction waits there until docs.WriteWaitBound
	// and is answered then, so the answer is waited for on the test's own deadline alone.
	requireShed := func(what, artifactID string) {
		t.Helper()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- serveRebuild(t, handler, artifactID) }()
		response := testwait.Receive(t, what, answered)
		t.Logf("with all %d slots held, %s was answered %d %s",
			apiWriteLimit, what, response.Code, strings.TrimSpace(response.Body.String()))
		if response.Code != http.StatusServiceUnavailable || refusalCode(response.Body.Bytes()) != apicode.ServiceBusy.V1Name() {
			t.Fatalf("%s with every slot held was answered %d %s, want 503 %s", what, response.Code, response.Body.String(), apicode.ServiceBusy.V1Name())
		}
	}
	requireShed("the rebuild of an id that names no artifact", uuid.NewString())
	requireShed("the rebuild of the document", artifact.ID)
	if after := updates(); after != before {
		t.Fatalf("the refused rebuild changed the document's updates from %d to %d", before, after)
	}
	if text, err := documentService.Text(ctx, artifact.ID); err != nil || text != "before\n" {
		t.Fatalf("the document after the refused rebuild reads %q (%v), want its own text", text, err)
	}

	release()
	refused := serveRebuild(t, handler, artifact.ID)
	if refused.Code != http.StatusConflict || refusalCode(refused.Body.Bytes()) != apicode.DocumentLoads.V1Name() {
		t.Fatalf("the rebuild once the slots were free was answered %d %s, want 409 %s", refused.Code, refused.Body.String(), apicode.DocumentLoads.V1Name())
	}
	if after := updates(); after != before {
		t.Fatalf("the refused rebuild changed the document's updates from %d to %d", before, after)
	}
}
