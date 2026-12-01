package api

import (
	"bytes"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A write whose COMMIT reached the database and was never answered may have landed: the server
// sent it and the database may have applied it before the socket timed out. It is answered 500
// COMMIT_OUTCOME_UNKNOWN with no Retry-After, and never the retryable 503 DATABASE_BUSY, which
// tells a client that nothing of the call committed and to send it again. The stall is armed on
// the first COMMIT sent after the comment's own insert, so it is that write's COMMIT that stalls
// and not one another transaction of the request pool sent before it.
func TestAWriteWhoseCommitTheDatabaseStopsAnsweringIsAnOutcomeNobodyKnows(t *testing.T) {
	// Not parallel: it swaps the default logger (captureDebugLog, logtest.SetDefault).
	const body = "A comment whose commit was never answered"
	socket := storetest.NewStalledSocket(store.RequestsPool)
	logs := captureDebugLog(t)
	handler, _, _ := newTestServer(t, testServerOptions{dialRequestPool: socket.Dial, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "The database stops answering a COMMIT", "A spec")

	commit := storetest.SimpleQuery("commit")
	var inserted atomic.Bool
	socket.StallAfterSent(func(sent []byte) bool {
		if bytes.Contains(sent, []byte(body)) {
			inserted.Store(true)
			return false
		}
		return inserted.Load() && commit(sent)
	})
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": body}, "alice")

	if !socket.Fired() {
		t.Fatal("the socket never timed out, so the write's COMMIT was answered as any other")
	}
	assertOutcomeUnknown(t, response.Result())
	if busy := logs.Lines("request found the database busy"); busy != "" || strings.Contains(response.Body.String(), apicode.DatabaseBusy.V1Name()) {
		t.Fatalf("the commit was offered as retryable:\n%s", busy)
	}
}
