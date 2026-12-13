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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	key := store.RoomKey(artifactID)
	if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("hold the document's room: %v", err)
	}
}

// A delete whose document's room another writer keeps past artifactRemovalLockWait waits for the
// room outside its transaction, holding the issue's owner, for that long and no longer, and then
// answers as a lock wait inside past artifactRemovalLockTimeout answered: 500 INTERNAL, with the
// document live.
func TestADeleteBehindARoomHeldPastItsBoundAnswersAsItsLockTimeoutDid(t *testing.T) {
	// Not parallel: it holds the delete's wait for the room to its 5 s bound on the wall clock.
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVH", "A document whose room stays held", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Held notes")
	holdDocumentRoom(t, database, document.ID)

	started := time.Now()
	response := removeDocument(t, handler, document.ID)
	waited := time.Since(started)
	t.Logf("the delete answered %d after %v", response.Code, waited)
	if refusal := decodeBody[refusedWrite](t, response); response.Code != http.StatusInternalServerError || refusal.Code != apicode.InternalError.V1Name() {
		t.Fatalf("the delete behind the held room: status=%d body=%s, want 500 %s", response.Code, response.Body.String(), apicode.InternalError.V1Name())
	}
	if waited < artifactRemovalLockWait {
		t.Errorf("the delete answered after %v, want it to have waited its %v for the room", waited, artifactRemovalLockWait)
	}
	if waited >= artifactRemovalLockWait+store.SessionLockTry {
		t.Errorf("the delete answered after %v, want no later than a try past its %v", waited, artifactRemovalLockWait)
	}
	if held := readDocument(t, handler, document.ID); held.ID != document.ID || held.DeletedAt != nil {
		t.Fatalf("the document after the delete that timed out = %#v, want %s live", held, document.ID)
	}
}

// documentMarked reads whether the document's row of artifact_deletions marks it deleted.
func documentMarked(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifact_deletions where artifact_id = $1 and deleted_at is not null)`, artifactID).Scan(&marked); err != nil {
		t.Fatalf("read whether document %s is marked deleted: %v", artifactID, err)
	}
	return marked
}

// requireNoAdvisoryLocks fails the test where backend pid still holds an advisory lock of the
// test's database once its request has answered.
func requireNoAdvisoryLocks(t *testing.T, database *store.Store, pid uint32) {
	t.Helper()
	var locks int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks where pid = $1 and locktype = 'advisory'
		  and database = (select oid from pg_database where datname = current_database())`, pid).Scan(&locks); err != nil {
		t.Fatalf("read the backend's advisory locks: %v", err)
	}
	if locks != 0 {
		t.Errorf("backend %d holds %d advisory locks after its answer, want none", pid, locks)
	}
}

// A delete released before its room-wait deadline writes the document's mark. Its wait and its
// write of the mark run in different virtualtransactions on the same backend, and no transaction
// of that backend stays open near the hold's length. The long-holder refusal above remains a
// separate control.
func TestADeleteBehindAContendedRoomWritesInAnotherTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVS", "A document behind a held room", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Held notes")
	deleteHandler, pid := oneConnectionHandler(t, deps)
	stop := storetest.SampleHeldWait(t, database, pid)
	response, identity := storetest.ContendedWrite(t, database,
		storetest.HeldKey(store.RoomKey(document.ID)).Writing("artifact_deletions"),
		func() *httptest.ResponseRecorder { return removeDocument(t, deleteHandler, document.ID) })
	samples := stop()
	if response.Code != http.StatusNoContent {
		t.Fatalf("delete the document after its room was released: status=%d body=%s, want 204",
			response.Code, response.Body.String())
	}
	if identity.PID != pid {
		t.Fatalf("witnessed backend %d, want the delete's backend %d", identity.PID, pid)
	}
	identity.RequireSeparate(t)
	t.Logf("the delete's longest sampled transaction was %v (%d samples)", samples.Longest, samples.Samples)
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("the delete's transaction was open %v, want under %v", samples.Longest, storetest.HeldWaitTransactionBound)
	}
	if !documentMarked(t, database, document.ID) {
		t.Fatal("the document is not marked deleted after its delete answered 204")
	}
	requireNoAdvisoryLocks(t, database, pid)
}

// A restore released before its room is let go clears the document's mark. It holds the
// document's writer slot and room before its transaction begins (docs.LiveWriteReservation), so
// its wait for the room and its clear of the mark run in different virtualtransactions on the
// same backend.
func TestARestoreBehindAContendedRoomWritesInAnotherTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RSTS", "A deleted document behind a held room", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Held notes")
	removedDocument(t, handler, document.ID)
	restoreHandler, pid := oneConnectionHandler(t, deps)
	stop := storetest.SampleHeldWait(t, database, pid)
	response, identity := storetest.ContendedWrite(t, database,
		storetest.HeldKey(store.RoomKey(document.ID)).Writing("artifact_deletions"),
		func() *httptest.ResponseRecorder {
			return dispatchRequest(t, restoreHandler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/restores", nil, "alice")
		})
	samples := stop()
	if response.Code != http.StatusOK {
		t.Fatalf("restore the document after its room was released: status=%d body=%s, want 200",
			response.Code, response.Body.String())
	}
	if identity.PID != pid {
		t.Fatalf("witnessed backend %d, want the restore's backend %d", identity.PID, pid)
	}
	identity.RequireSeparate(t)
	t.Logf("the restore's longest sampled transaction was %v (%d samples)", samples.Longest, samples.Samples)
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("the restore's transaction was open %v, want under %v", samples.Longest, storetest.HeldWaitTransactionBound)
	}
	if documentMarked(t, database, document.ID) {
		t.Fatal("the document is still marked deleted after its restore answered 200")
	}
	requireNoAdvisoryLocks(t, database, pid)
}

// A delete of the issue's primary document is refused, 409 ARTIFACT_NOT_DELETABLE, before it
// waits for the document's room: the row its hold reads under the owner refuses it, so the hold
// ends at the owner (heldRowEnds), and the transaction refuses it at once while another writer
// keeps the room.
func TestARefusedDeleteIsRefusedBeforeAnyWaitForTheRoom(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVC", "A spec behind a held room", "Spec")
	holdDocumentRoom(t, database, issue.PrimaryArtifactID)

	started := time.Now()
	response := removeDocument(t, handler, issue.PrimaryArtifactID)
	waited := time.Since(started)
	if refusal := decodeBody[refusedWrite](t, response); response.Code != http.StatusConflict || refusal.Code != apicode.ArtifactNotDeletable.V1Name() {
		t.Fatalf("the delete of the spec behind a held room: status=%d body=%s, want 409 %s", response.Code, response.Body.String(), apicode.ArtifactNotDeletable.V1Name())
	}
	if waited >= store.SessionLockTry {
		t.Errorf("the refusal came after %v, want it before any wait for the room", waited)
	}
}

// A delete that read its document deleted before its hold took the owner, and whose document a
// restore cleared while it waited for the owner, deletes it, and waits for the room another writer
// keeps outside its transaction as any delete does: its hold decides from the row it reads under
// the owner (heldRowEnds), not from the row it read before.
func TestADeleteOfADocumentRestoredWhileItWaitedForTheOwnerWaitsForTheRoomOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVR", "A document restored behind the owner", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Restored notes")
	removedDocument(t, handler, document.ID)
	ctx := context.Background()
	hold := func(what string, lock storetest.HeldWaitLock) pgx.Tx {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the %s's holder: %v", what, err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if err := lock.Take(ctx, holder); err != nil {
			t.Fatalf("hold the %s: %v", what, err)
		}
		return holder
	}
	owner := hold("issue's owner", storetest.HeldOwner(store.IssueOwner(issue.Key), store.OwnerHoldStatement))
	deleteHandler, pid := oneConnectionHandler(t, deps)
	stop := storetest.SampleHeldWait(t, database, pid)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- removeDocument(t, deleteHandler, document.ID) }()
	waitForLockWait(t, database, "%owner_lock_hold%", answered)

	if _, err := database.Pool.Exec(ctx, clearedMarkStatement, document.ID); err != nil {
		t.Fatalf("clear the document's mark as a restore does: %v", err)
	}
	room := hold("document's room", storetest.HeldKey(store.RoomKey(document.ID)))
	if err := owner.Rollback(ctx); err != nil {
		t.Fatalf("let the issue's owner go: %v", err)
	}
	waitForLockWait(t, database, "%(hashtext($1))%", answered)
	time.Sleep(store.SessionLockTry + 500*time.Millisecond)
	if err := room.Rollback(ctx); err != nil {
		t.Fatalf("let the document's room go: %v", err)
	}
	response := <-answered
	samples := stop()
	if response.Code != http.StatusNoContent {
		t.Fatalf("the delete of the restored document: status=%d body=%s, want 204", response.Code, response.Body.String())
	}
	t.Logf("the delete's longest sampled transaction was %v (%d samples)", samples.Longest, samples.Samples)
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("the delete's transaction was open %v, want under %v: it waited for the room inside it", samples.Longest, storetest.HeldWaitTransactionBound)
	}
	if !documentMarked(t, database, document.ID) {
		t.Fatal("the document is not marked deleted after its delete answered 204")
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
