package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldColdReadStore holds, once armed with a room, the first read of that room's stored document
// a write's fork makes - an unprepared cold fork's load (Load) or a preparation's decoded read
// (LoadDocument) - until release is closed, telling entered once it is there.
type heldColdReadStore struct {
	docs.VersionedStore
	room    atomic.Pointer[string]
	entered chan struct{}
	release chan struct{}
}

func (s *heldColdReadStore) holdRead(room string) {
	armed := s.room.Load()
	if armed == nil || *armed != room || !s.room.CompareAndSwap(armed, nil) {
		return
	}
	close(s.entered)
	<-s.release
}

func (s *heldColdReadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	s.holdRead(room)
	return s.VersionedStore.Load(ctx, room)
}

func (s *heldColdReadStore) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	s.holdRead(room)
	return s.VersionedStore.LoadDocument(ctx, room)
}

// An edit of a document no room holds reads the stored document before its transaction opens
// (docs.WithPrepared): while that read is held, the edit holds neither a transaction nor its
// issue's owner lock, so another write of the same issue - an edit of the issue's other document -
// is answered at once rather than waiting out the read. Released, the held edit lands as well.
func TestAColdEditLetsItsIssuesOtherWritersThroughWhileItReadsTheStore(t *testing.T) {
	t.Parallel()
	var held *heldColdReadStore
	handler, _, deps := newTestServer(t, testServerOptions{
		settle: time.Hour,
		persistence: func(database *store.Store) docs.VersionedStore {
			held = &heldColdReadStore{VersionedStore: docs.NewPgVersioned(database), entered: make(chan struct{}), release: make(chan struct{})}
			return held
		},
	})
	issue := createArtifactIssue(t, handler)
	upload := func(name string) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": "Alpha paragraph.\n\nBravo paragraph.\n",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		artifactID := decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response).Artifact.ID
		// No room of the document stays resident, so its next write forks the stored document.
		_ = deps.Docs.Evict(context.Background(), artifactID)
		return artifactID
	}
	first, second := upload("first.md"), upload("second.md")
	edit := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Bravo", "with": "Charlie"}}}

	held.room.Store(&first)
	// Released once whatever the test meets, so a failure leaves no request held for the cleanups.
	release := sync.OnceFunc(func() { close(held.release) })
	defer release()
	heldRequest := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+first+"/edits", edit, "alice")
	heldResponse := httptest.NewRecorder()
	heldDone := make(chan struct{})
	go func() {
		defer close(heldDone)
		handler.ServeHTTP(heldResponse, heldRequest)
	}()
	testwait.Receive(t, "the first edit's read of its stored document", held.entered)

	otherRequest := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+second+"/edits", edit, "alice")
	other := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, otherRequest)
		other <- response
	}()
	answered := testwait.Receive(t, "the issue's other edit to be answered while the first reads the store", other)
	release()
	if answered.Code != http.StatusOK {
		t.Fatalf("the issue's other edit: status=%d body=%s", answered.Code, answered.Body.String())
	}
	testwait.Receive(t, "the first edit to be answered once its read is released", heldDone)
	if heldResponse.Code != http.StatusOK {
		t.Fatalf("the first edit: status=%d body=%s", heldResponse.Code, heldResponse.Body.String())
	}
	for _, artifactID := range []string{first, second} {
		text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
		if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "Charlie paragraph.") || strings.Contains(text.Body.String(), "Bravo") {
			t.Fatalf("document %s after its edit: status=%d body=%s, want the edit's text", artifactID, text.Code, text.Body.String())
		}
	}
}

// A browser mark already durable in a cold document is verified from the prepared read, not
// from a room loaded under the comment's owner lock.
func TestACommentMarkAnchorPreparesItsColdDocumentOutsideTheTransaction(t *testing.T) {
	t.Parallel()
	var service *docs.Service
	var held *heldColdReadStore
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		held = &heldColdReadStore{VersionedStore: docs.NewPgVersioned(database), entered: make(chan struct{}), release: make(chan struct{})}
		service = docs.New(docs.Deps{Store: database, Persistence: held, Settle: time.Hour})
		t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
		return service
	})
	issue := createInteractionIssue(t, handler, "TEST", "Cold mark", "The quick brown fox")
	writeBrowserMark(t, database, service, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind: docs.MarkComment, ID: "cold-browser-mark", By: model.Actor{Kind: "user", ID: "alice"},
	}, "quick")
	if err := service.Evict(context.Background(), issue.PrimaryArtifactID); err != nil {
		t.Fatal(err)
	}
	held.room.Store(&issue.PrimaryArtifactID)
	release := sync.OnceFunc(func() { close(held.release) })
	defer release()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "why", "anchor": map[string]any{"artifact": "spec", "mark_id": "cold-browser-mark"},
	}, "alice")
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(response, request)
	}()
	testwait.Receive(t, "the comment's cold marker preparation", held.entered)
	other := make(chan *httptest.ResponseRecorder, 1)
	otherRequest := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"title": "Owner remains writable"}, "alice")
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, otherRequest)
		other <- answer
	}()
	answer := testwait.Receive(t, "the same owner's writer during marker preparation", other)
	if answer.Code != http.StatusOK {
		t.Fatalf("write beside marker preparation: status=%d body=%s", answer.Code, answer.Body.String())
	}
	release()
	testwait.Receive(t, "the comment after its marker preparation", done)
	if response.Code != http.StatusCreated {
		t.Fatalf("create cold marker comment: status=%d body=%s", response.Code, response.Body.String())
	}
	comment := decodeBody[model.Comment](t, response)
	if comment.Anchor == nil || comment.Anchor.MarkID != "cold-browser-mark" || comment.Anchor.Quote != "quick" {
		t.Fatalf("cold marker comment anchor = %#v", comment.Anchor)
	}
}
