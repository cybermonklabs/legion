package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An unkeyed close settles its issue's documents before its own transaction opens
// (settleIssueBeforeClose), and that settlement is the caller's write: its transaction, which docs
// opens on the pool directly (settleRoomWithin), holds a slot of the write limit at the pool's door
// while it waits on the issue's owner lock. So closes whose settlements all wait on one owner lock
// hold at most apiWriteLimit of the pool's connections, the writes past them are refused 503
// SERVICE_BUSY at their entry, and a read is answered from the connections the limit leaves. A
// settlement holding no slot would let the closes hold every connection of the pool, and the read
// would wait with them until the first close's write-request bound ended its wait.
//
// The issue's spec owes a settlement (an edit on a server whose settlement waits an hour), and the
// issue's owner lock is held from a connection of a pool of the test's own, which also reads the
// lock waits, so neither takes a connection of the server's pool. The closes are sent one at a
// time, each only once the one before waits on the lock, so no close's entry probe meets another's
// and refuses it. After the 48, as many more closes are sent as the pool has connections past the
// limit: each is refused, where without the settlement's slot they would wait on the lock and the
// pool would have none left for the read. The read must be answered before the first close's
// write-request bound, the earliest moment a close's wait could give a connection back. Then the
// lock goes, and the 48 closes finish: the first to take the issue's lock closes it, 200, and each
// of the others is answered 409 ISSUE_CLOSED, the issue done and every slot free.
func TestUnkeyedClosesWhoseSettlementsWaitOnOneOwnerLockHoldWriteSlots(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issueKey, artifactID := seedCancelledWriteIssue(t, handler, served)
	if edit := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice"); edit.Code != http.StatusOK {
		t.Fatalf("edit the issue's spec: status=%d body=%s", edit.Code, edit.Body.String())
	}
	awaitBackgroundWrites(t, served)
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read the settlement the spec owes: %v", err)
	}
	if !owed {
		t.Fatal("the issue's spec owes no settlement, so the closes below settle nothing and test nothing")
	}
	connections := int(database.Pool.Config().MaxConns)
	if connections <= apiWriteLimit {
		t.Fatalf("the server's pool has %d connections, no more than the write limit's %d, so the test proves nothing", connections, apiWriteLimit)
	}
	if free := freeWriteSlots(&served.writes); free != apiWriteLimit {
		t.Fatalf("the limit has %d of its %d slots free before the closes, want all of them", free, apiWriteLimit)
	}

	// The holder and the reads of the lock waits, on two connections outside the server's pool.
	outside := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns, config.MinConns = 2, 0 })
	holder, err := outside.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction holding %s's owner lock: %v", issueKey, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(context.Background(), holder, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", issueKey, err)
	}

	sendClose := func() chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		serveInBackground(t, handler, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issueKey,
			map[string]string{"status": "done"}, "alice"), answered)
		return answered
	}
	firstSent := time.Now()
	closes := make([]chan *httptest.ResponseRecorder, apiWriteLimit)
	for index := range closes {
		closes[index] = sendClose()
		awaitLockWaiters(t, outside, index+1)
	}
	if free := freeWriteSlots(&served.writes); free != 0 {
		t.Errorf("%d unkeyed closes whose settlements wait on %s's owner lock hold %d of the %d slots of the write limit, want all of them",
			apiWriteLimit, issueKey, apiWriteLimit-free, apiWriteLimit)
	}

	// The writes past the limit: each is answered, or, where the settlement holds no slot, waits on
	// the lock and holds a connection, until the pool has none left.
	past := make([]chan *httptest.ResponseRecorder, connections-apiWriteLimit)
	for index := range past {
		past[index] = sendClose()
	}
	testwait.UntilPolling(t, 5*time.Millisecond, "each close past the limit to be answered or to wait on the lock", func() (int, bool) {
		settled := lockWaiters(t, outside) - apiWriteLimit
		for _, answered := range past {
			settled += len(answered)
		}
		return settled, settled >= len(past)
	})

	reads := make(chan *httptest.ResponseRecorder, 1)
	serveInBackground(t, handler, newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issueKey, nil, "alice"), reads)
	read := awaitAnswer(t, reads, "a read of the issue while its closes wait on its owner lock")
	readAnswered := time.Now()
	if read.Code != http.StatusOK {
		t.Errorf("a read of %s while its closes wait on its owner lock was answered %d %s, want 200", issueKey, read.Code, read.Body.String())
	}
	if bound := firstSent.Add(docs.WriteRequestBound); !readAnswered.Before(bound) {
		t.Errorf("a read of %s waited behind the closes holding the pool: it was answered %s after the first close was sent, no earlier than that close's write-request bound (%s) let its wait go",
			issueKey, readAnswered.Sub(firstSent).Round(time.Millisecond), docs.WriteRequestBound)
	}
	// A close answered while the lock was held has failed the test already, and is not waited for
	// again below.
	early := make([]bool, len(closes))
	for index, answered := range closes {
		if len(answered) > 0 {
			early[index] = true
			response := <-answered
			t.Errorf("close %d of the %d was answered %d %s while the owner lock was held, want it waiting", index+1, apiWriteLimit, response.Code, response.Body.String())
		}
	}

	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let go of %s's owner lock: %v", issueKey, err)
	}
	for index, answered := range past {
		response := awaitAnswer(t, answered, "a close past the limit")
		if response.Code != http.StatusServiceUnavailable || refusalCode(response.Body.Bytes()) != apicode.ServiceBusy.V1Name() {
			t.Errorf("close %d past the limit's %d was answered %d %s, want 503 %s",
				index+1, apiWriteLimit, response.Code, response.Body.String(), apicode.ServiceBusy.V1Name())
		}
	}
	closed := 0
	for index, answered := range closes {
		if early[index] {
			continue
		}
		switch response := awaitAnswer(t, answered, "a close once the owner lock was let go"); {
		case response.Code == http.StatusOK:
			closed++
		case response.Code != http.StatusConflict || refusalCode(response.Body.Bytes()) != apicode.IssueClosed.V1Name():
			t.Errorf("close %d of the %d was answered %d %s once the owner lock was let go, want 200, or 409 %s once another had closed the issue",
				index+1, apiWriteLimit, response.Code, response.Body.String(), apicode.IssueClosed.V1Name())
		}
	}
	if closed != 1 {
		t.Errorf("%d of the %d closes were answered 200 once the owner lock was let go, want exactly one", closed, apiWriteLimit)
	}
	awaitBackgroundWrites(t, served)
	var status string
	if err := database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issueKey).Scan(&status); err != nil {
		t.Fatalf("read %s: %v", issueKey, err)
	}
	if status != "done" {
		t.Errorf("%s is %s once its closes have answered, want done", issueKey, status)
	}
	if free := freeWriteSlots(&served.writes); free != apiWriteLimit {
		t.Errorf("once the closes have answered, the limit has %d of its %d slots free, want all of them", free, apiWriteLimit)
	}
}
