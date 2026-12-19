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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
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

// documentStands reads whether the artifact row of artifactID is still there.
func documentStands(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifacts where id = $1)`, artifactID).Scan(&stands); err != nil {
		t.Fatalf("read whether document %s stands: %v", artifactID, err)
	}
	return stands
}

// removalApplication names the pool of the server whose removal of a document a test holds a lock
// against.
const removalApplication = "artifact-removal"

// removalCase is a database whose server runs on a pool named removalApplication and holds an
// issue of project key and one untouched document of it, named name: it answers the issue's key
// and the document.
func removalCase(t *testing.T, key, name string) (*store.Store, http.Handler, string, model.Artifact) {
	t.Helper()
	database := storetest.Open(t)
	named := storetest.InvocationStore(t, database, removalApplication)
	handler, _, _ := newTestServer(t, testServerOptions{store: named, settle: time.Hour})
	issue := createInteractionIssue(t, handler, key, "A document whose removal meets a held lock", "Spec")
	return database, handler, issue.Key, emptyDocument(t, handler, issue.Key, name)
}

// requireWaitedInTries fails t unless the witness saw more than one transaction of the call wait
// for the held lock: a call that waits outside its transactions waits in tries of
// store.SessionLockTry, each a transaction of its own, where a wait inside one transaction is one.
func requireWaitedInTries(t *testing.T, held string, invocation storetest.Invocation) {
	t.Helper()
	if len(invocation.Waiting) < 2 {
		t.Errorf("%d transactions of the removal were seen waiting for %s, want more than one: it waited inside one transaction rather than in tries outside it", len(invocation.Waiting), held)
	}
}

// A removal whose document's room another writer holds for 6 s, past artifactRemovalLockWait,
// waits for the room outside its transaction, holding the issue's owner, in tries, for that bound
// and no longer, and then answers 500 INTERNAL, as legion-envoy-v36.7.0's lock wait inside past its
// 5 s lock_timeout answers, with the document standing (Verification v30, a moved lock wait's head
// test): it answered before the holder let go, every transaction of the server's ended within 5 s,
// more than one was seen waiting, and it committed no delete of the artifact row.
func TestARemovalBehindARoomHeldPastItsBoundWaitsOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, handler, _, document := removalCase(t, "RMVH", "Held notes")
	storetest.RecordInvocationWrites(t, database, "artifacts")
	started := time.Now()
	response, invocation := storetest.WitnessInvocation(t, database, removalApplication, storetest.InvocationKey(`hashtext($1)`, document.ID),
		func(context.Context) *httptest.ResponseRecorder { return removeDocument(t, handler, document.ID) })
	waited := time.Since(started)
	t.Logf("the removal answered %d after %v", response.Code, waited)
	if refusal := decodeBody[refusedWrite](t, response); response.Code != http.StatusInternalServerError || refusal.Code != apicode.InternalError.V1Name() {
		t.Fatalf("the removal behind the held room: status=%d body=%s, want 500 %s", response.Code, response.Body.String(), apicode.InternalError.V1Name())
	}
	invocation.RequireNoWait(t)
	requireWaitedInTries(t, "the held room", invocation)
	if waited < artifactRemovalLockWait {
		t.Errorf("the removal answered after %v, want it to have waited its %v for the room", waited, artifactRemovalLockWait)
	}
	if !documentStands(t, database, document.ID) {
		t.Fatal("the document is gone after the removal that gave up on its room")
	}
}

// A removal whose document's room another writer releases before artifactRemovalLockWait removes
// the document. Its wait for the room and its first write under it, the document's node stated
// gone, run in different virtualtransactions on the same backend, and no transaction of that
// backend stays open near the hold's length. The node's write is the one witnessed: the deletes
// before and after it are tries, which the witness's hold of their table would refuse at once.
func TestARemovalBehindAContendedRoomWritesInAnotherTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVS", "A removable document behind a held room", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Untouched notes")
	removalHandler, pid := oneConnectionHandler(t, deps)
	stop := storetest.SampleHeldWait(t, database, pid)
	response, identity := storetest.ContendedWrite(t, database,
		storetest.HeldKey(store.RoomKey(document.ID)).Writing("graph_nodes"),
		func() *httptest.ResponseRecorder { return removeDocument(t, removalHandler, document.ID) })
	samples := stop()
	if response.Code != http.StatusNoContent {
		t.Fatalf("remove the document after its room was released: status=%d body=%s, want 204",
			response.Code, response.Body.String())
	}
	if identity.PID != pid {
		t.Fatalf("witnessed backend %d, want the removal's backend %d", identity.PID, pid)
	}
	identity.RequireSeparate(t)
	t.Logf("the removal's longest sampled transaction was %v (%d samples)", samples.Longest, samples.Samples)
	if samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Errorf("the removal's transaction was open %v, want under %v", samples.Longest, storetest.HeldWaitTransactionBound)
	}
	if documentStands(t, database, document.ID) {
		t.Fatal("the document is still there after its removal answered 204")
	}
	requireNoAdvisoryLocks(t, database, pid)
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
	if !documentStands(t, database, document.ID) {
		t.Fatal("the closed issue's document is gone after the refusal")
	}
}

// A removal, beside a writer that holds the issue's owner lock for 6 s, waits for it before its
// transaction begins (Verification v30, a moved lock wait's head test): from before the wait until
// the delete commits, every transaction of the server's ends within 5 s, its bounded tries
// included; no transaction that waited is the one that deletes the artifact row; that one began
// after the holder let go; and the document is gone.
func TestARemovalWaitsForTheIssuesOwnerLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, handler, issue, document := removalCase(t, "RMVO", "Owner-held notes")
	storetest.RecordInvocationWrites(t, database, "artifacts")
	response, invocation := storetest.WitnessInvocation(t, database, removalApplication, ownerHold(issue),
		func(context.Context) *httptest.ResponseRecorder { return removeDocument(t, handler, document.ID) })
	if response.Code != http.StatusNoContent {
		t.Fatalf("the removal beside the held owner: status=%d body=%s, want 204", response.Code, response.Body.String())
	}
	invocation.RequireMovedWait(t)
	if documentStands(t, database, document.ID) {
		t.Fatal("the document is still there after its removal answered 204")
	}
}

// heldScopeRow is a transaction shaped as the reference rebuild's delete of the scope rows it owes
// (refs' rebuild pass), which takes neither the issue's owner lock nor the document's room: it
// holds the document's row of refs_grammar_owed.
func heldScopeRow(artifactID string) storetest.InvocationHold {
	return storetest.InvocationRows(`select 1 from refs_grammar_owed where kind = 'scope' and id = '` + artifactID + `' for update`)
}

// A removal, beside a transaction that holds for 6 s a row of what the document leaves - its owed
// scope row of the reference grammar's queue - waits for that row outside its transaction
// (Verification v30, a moved lock wait's head test): the delete of that queue's rows is a try
// (store.WriteBatch.QueueTry, in refs.ForgetDocument) that rolls the removal back, and the removal
// waits for the row outside any transaction (store.Pool.WaitForRefusedTry), in tries, for
// artifactRemovalLockWait all told, past which it answers 500 INTERNAL, as legion-envoy-v36.7.0's
// wait inside past its 5 s lock_timeout answers. It answered before the holder let go, every
// transaction of the server's ended within 5 s, more than one was seen waiting, and it committed
// no delete of the artifact row; sent again once the holder let go, it removes the document and
// its owed row.
func TestARemovalWaitsForAHeldRowOfWhatTheDocumentLeavesOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, handler, _, document := removalCase(t, "RMVR", "Row-held notes")
	if _, err := database.Pool.Exec(t.Context(), `insert into refs_grammar_owed (kind, id) values ('scope', $1::uuid)
		on conflict do nothing`, document.ID); err != nil {
		t.Fatal(err)
	}
	storetest.RecordInvocationWrites(t, database, "artifacts")
	response, invocation := storetest.WitnessInvocation(t, database, removalApplication, heldScopeRow(document.ID),
		func(context.Context) *httptest.ResponseRecorder { return removeDocument(t, handler, document.ID) })
	if refusal := decodeBody[refusedWrite](t, response); response.Code != http.StatusInternalServerError || refusal.Code != apicode.InternalError.V1Name() {
		t.Fatalf("the removal beside the held row: status=%d body=%s, want 500 %s", response.Code, response.Body.String(), apicode.InternalError.V1Name())
	}
	invocation.RequireNoWait(t)
	requireWaitedInTries(t, "the held row", invocation)
	if !documentStands(t, database, document.ID) {
		t.Fatal("the document is gone after the removal that gave up on the held row")
	}
	removedDocument(t, handler, document.ID)
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from refs_grammar_owed where id = $1::uuid)`, document.ID).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if documentStands(t, database, document.ID) || owed {
		t.Errorf("after the removal sent again the document stands %t and its owed rows stand %t, want neither", documentStands(t, database, document.ID), owed)
	}
}

// removalColdPageCharge is a page read cold, the 0.687 ms a page Cloud SQL took in production
// (comment_list_rows.go), and removalReadBound the most one read of the removal's transaction may
// cost with every page it touches charged so: half of the 2.5 s past which the transaction recipe
// slices a whole-table read, as the transaction holds its other reads and its deletes beside it.
const (
	removalColdPageCharge = 687 * time.Microsecond
	removalReadBound      = 1250 * time.Millisecond
)

// The removal's read of what points at the document (artifactPointsQuery) reads each table through
// an index alone, with its values and under the generic plan a statement pgx caches can settle on:
// with sequential scans off, as a small fixture needs, neither plan scans any of comments, asks,
// artifact_reviews, check_results and user_document_reads whole, so its cost is a few pages of
// each index whatever the tables hold, and every page it touches, charged as a cold read, stays
// within removalReadBound. legion-envoy-v36.7.0's read scans comments and asks whole.
func TestTheRemovalsReadOfWhatPointsAtTheDocumentReadsIndexesAlone(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "RMVP", "A document whose pointers are read", "Spec")
	document := emptyDocument(t, handler, issue.Key, "Pointed notes")
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `analyze comments, asks, artifact_reviews, check_results, user_document_reads`); err != nil {
		t.Fatal(err)
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the generic plan: %v", err)
	}
	defer connection.Release()
	noSeqScan := "set local enable_seqscan = off"
	arguments := []any{document.ID, document.ID, issue.Key}
	types, literals := statementLiterals(t, connection, artifactPointsQuery, arguments)
	plans := []struct {
		name string
		plan json.RawMessage
	}{
		{"with its values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, artifactPointsQuery, []string{noSeqScan}, arguments...)},
		{"under the generic plan", explaintest.AnalyzedGenericPlan(t, ctx, connection, "artifact_points", artifactPointsQuery, types, literals, noSeqScan)},
	}
	for _, read := range plans {
		for _, table := range []string{"comments", "asks", "artifact_reviews", "check_results", "user_document_reads"} {
			if explaintest.SeqScansRelation(t, read.plan, table) {
				t.Errorf("the read of what points at the document %s scans %s whole:\n%s", read.name, table, explaintest.Outline(t, read.plan))
			}
		}
		root := explaintest.Nodes(t, read.plan)[0]
		pages := root.SharedHitBlocks + root.SharedReadBlocks
		charge := time.Duration(pages) * removalColdPageCharge
		t.Logf("the read of what points at the document %s touched %.0f pages, %v charged cold", read.name, pages, charge)
		if charge > removalReadBound {
			t.Errorf("the read of what points at the document %s costs %v cold (%.0f pages), want at most %v", read.name, charge, pages, removalReadBound)
		}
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
