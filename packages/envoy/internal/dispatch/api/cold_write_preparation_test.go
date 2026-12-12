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
	"github.com/sjawhar/envoy/internal/testcleanup"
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
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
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

// lateMarkStore runs write once, on the first load of the armed room's room (Load): the load a
// comment's wait for its browser's mark makes, outside the comment's transaction, to hear the
// mark's update (docs' awaitMark). So the mark lands while that wait runs, as a browser's append
// still in flight when its comment is posted lands.
type lateMarkStore struct {
	docs.VersionedStore
	room  atomic.Pointer[string]
	write func()
}

func (s *lateMarkStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if armed := s.room.Load(); armed != nil && *armed == room && s.room.CompareAndSwap(armed, nil) {
		go s.write()
	}
	return s.VersionedStore.Load(ctx, room)
}

// writeClosedIssueBrowserMark stands in for a browser that writes its comment mark into a closed
// issue's document, which a comment's anchor writes there (docs.WithCommentMarks), committed in a
// transaction of its own.
func writeClosedIssueBrowserMark(database *store.Store, service *docs.Service, artifactID string, mark docs.MarkSpec, quote string) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.MarkQuote(docs.WithCommentMarks(joined), artifactID, mark, quote, nil); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// closedMarkIssue is an issue closed through its route whose spec has no room resident, on a
// document service storing through what persisting makes, which waits markWait for a browser's
// mark.
func closedMarkIssue(t *testing.T, persisting func(*store.Store) docs.VersionedStore, markWait time.Duration) (http.Handler, *store.Store, *docs.Service, string, string) {
	t.Helper()
	var service *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{
			Store: database, Persistence: persisting(database), Settle: time.Hour, MarkWait: markWait,
			Identity: headerIdentity(database),
		})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		return service
	})
	issue := createInteractionIssue(t, handler, "TEST", "Closed mark", "The quick brown fox")
	closeIssue(t, handler, issue.Key)
	if err := service.Evict(context.Background(), issue.PrimaryArtifactID); err != nil {
		t.Fatalf("evict the spec's room: %v", err)
	}
	return handler, database, service, issue.Key, issue.PrimaryArtifactID
}

// A comment anchored to a browser's mark on a closed issue reads the mark from the stored document,
// and the browser's append of it can still be on its way. The comment's transaction finds no mark
// and waits for nothing under the issue's owner lock; the route waits for the mark outside every
// transaction under the comment's own mark (docs.WithCommentMarks), which loads the document's
// room owner-verified on the closed issue, as the comment's anchor does there. The mark that lands
// meanwhile anchors the comment, answered 201 as a comment on a closed issue is, not 409
// ISSUE_CLOSED.
func TestACommentOnAClosedIssueAnchorsABrowserMarkThatLandsWhileItWaits(t *testing.T) {
	t.Parallel()
	var late *lateMarkStore
	handler, database, service, key, artifactID := closedMarkIssue(t, func(database *store.Store) docs.VersionedStore {
		late = &lateMarkStore{VersionedStore: docs.NewPgVersioned(database)}
		return late
	}, 30*time.Second)
	written := make(chan error, 1)
	late.write = func() {
		written <- writeClosedIssueBrowserMark(database, service, artifactID, docs.MarkSpec{
			Kind: docs.MarkComment, ID: "late-browser-mark", By: model.Actor{Kind: "user", ID: "alice"},
		}, "quick")
	}
	late.room.Store(&artifactID)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "why", "anchor": map[string]any{"artifact": "spec", "mark_id": "late-browser-mark"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("comment on the closed issue's late browser mark: status=%d body=%s", created.Code, created.Body.String())
	}
	if err := testwait.Receive(t, "the browser mark's write", written); err != nil {
		t.Fatalf("write the browser's mark: %v", err)
	}
	comment := decodeBody[model.Comment](t, created)
	if comment.Anchor == nil || comment.Anchor.MarkID != "late-browser-mark" || comment.Anchor.Quote != "quick" {
		t.Fatalf("the comment's anchor = %#v, want the late browser mark on quick", comment.Anchor)
	}
}

// The same comment, whose browser's mark never reaches the store: the wait outside the transaction
// ends with its time, and the comment is answered 409 ANCHOR_MISSING, which the browser's margin
// recovers from by writing the mark again, as it was answered when the wait ran inside the
// transaction - not 409 ISSUE_CLOSED, since a closed issue still takes a comment.
func TestACommentOnAClosedIssueWhoseBrowserMarkNeverLandsIsAnchorMissing(t *testing.T) {
	t.Parallel()
	handler, database, _, key, _ := closedMarkIssue(t, func(database *store.Store) docs.VersionedStore {
		return docs.NewPgVersioned(database)
	}, 50*time.Millisecond)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "why", "anchor": map[string]any{"artifact": "spec", "mark_id": "ghost"},
	}, "alice")
	if created.Code != http.StatusConflict || !strings.Contains(created.Body.String(), `"code":"ANCHOR_MISSING"`) {
		t.Fatalf("comment on a closed issue's missing browser mark: status=%d body=%s, want 409 ANCHOR_MISSING", created.Code, created.Body.String())
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, key).Scan(&comments); err != nil {
		t.Fatalf("count comments: %v", err)
	}
	if comments != 0 {
		t.Fatalf("the refused comment recorded %d comments", comments)
	}
}
