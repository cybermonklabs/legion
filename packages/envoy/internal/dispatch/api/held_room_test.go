package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// holdDocumentRoom takes the room lock of document artifactID in a transaction of the test's own,
// the lock a room's batch of browser updates, a compaction or a snapshot holds, and keeps it until
// t ends.
func holdDocumentRoom(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the room's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	key := store.RoomKey(artifactID)
	if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("hold the document's room: %v", err)
	}
}

// A removal whose document's room another writer keeps past artifactRemovalLockWait waits for the
// room outside its transaction, holding the issue's owner, for that long and no longer, and then
// answers as a lock wait inside past artifactRemovalLockTimeout answered: 500 INTERNAL, with the
// document standing.
func TestARemovalBehindARoomHeldPastItsBoundAnswersAsItsLockTimeoutDid(t *testing.T) {
	// Not parallel: it holds the removal's wait for the room to its 5 s bound on the wall clock.
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVH", "A document whose room stays held", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Held notes")
	holdDocumentRoom(t, database, document.ID)

	started := time.Now()
	response := removeDocument(t, handler, document.ID)
	waited := time.Since(started)
	t.Logf("the removal answered %d after %v", response.Code, waited)
	if refusal := decodeBody[refusedWrite](t, response); response.Code != http.StatusInternalServerError || refusal.Code != apicode.InternalError.V1Name() {
		t.Fatalf("the removal behind the held room: status=%d body=%s, want 500 %s", response.Code, response.Body.String(), apicode.InternalError.V1Name())
	}
	if waited < artifactRemovalLockWait {
		t.Errorf("the removal answered after %v, want it to have waited its %v for the room", waited, artifactRemovalLockWait)
	}
	if waited >= artifactRemovalLockWait+store.SessionLockTry {
		t.Errorf("the removal answered after %v, want no later than a try past its %v", waited, artifactRemovalLockWait)
	}
	if held := readDocument(t, handler, document.ID); held.ID != document.ID {
		t.Fatalf("the document after the removal that timed out = %#v, want %s", held, document.ID)
	}
}

// A removal of a closed issue's document is refused, 409 ISSUE_CLOSED, before it waits for the
// document's room: once the hold holds the issue's owner it reads the issue closed and ends there
// (removalRoomHold), so the transaction refuses it at once while another writer keeps the room.
func TestAClosedIssuesRemovalIsRefusedBeforeAnyWaitForTheRoom(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVC", "A closed issue's held document", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Closed held notes")
	closeIssue(t, handler, issue.Key)
	holdDocumentRoom(t, database, document.ID)

	started := time.Now()
	response := removeDocument(t, handler, document.ID)
	waited := time.Since(started)
	assertRefusedOnClosedIssue(t, "a removal behind a held room", response)
	if waited >= store.SessionLockTry {
		t.Errorf("the refusal came after %v, want it before any wait for the room", waited)
	}
	if held := readDocument(t, handler, document.ID); held.ID != document.ID {
		t.Fatalf("the closed issue's document after the refusal = %#v, want %s", held, document.ID)
	}
}

// An edit with no operation, which is how a caller reads a document's token, answers 200 through
// the edits route, whose reservation holds the document's writer slot before its transaction
// begins (applyEditsIn): the read of the document it makes waits on no slot of its own. The request
// carries a deadline, so a read that waited on that slot would answer an error at it rather than
// hang the test.
func TestAnEditWithNoOperationAnswersUnderItsOwnReservation(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "EDNO", "An edit with no operation", "# Spec\n\nA passage.\n")
	body, err := json.Marshal(map[string]any{"ops": []map[string]string{}, "actor": sessionActor()})
	if err != nil {
		t.Fatalf("encode the edit: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"applied":0`) || !strings.Contains(response.Body.String(), `"token":"`) {
		t.Fatalf("the edit with no operation: status=%d body=%s, want 200 with no operation applied and the document's token", response.Code, response.Body.String())
	}
}
