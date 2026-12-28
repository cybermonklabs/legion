package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The row-security stamp of a reference locks the message it names for key share. An issue create writes its references
// while it holds the project's lock, which a dismissal of an Agent thread takes after the thread's root.
func TestAnIssueThatCitesAnAgentThreadsRootDoesNotWaitForItsDismissal(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	seed := seedInboxReadOn(t, testServerOptions{inboxStatementBound: pastTheRun, logger: logger})
	body := dismissBody(t, seed.database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	held := holdGateThread(t, seed.database, seed.document)
	dismissal := startRequest(func() *httptest.ResponseRecorder {
		return postInboxDismiss(t, seed.handler, "alice", body)
	})
	storetest.WaitForStatementBehind(t, seed.database, held.tx, inboxReadLockThreads)

	create := startRequest(func() *httptest.ResponseRecorder {
		return dispatchRequest(t, seed.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": "Follow up",
			"spec": "As asked in dispatch://" + seed.firstIssue + "/message/" + seed.agent + ".",
		}, "bob")
	})
	waited := testwait.Until(t, "the create to answer, or to wait behind the dismissal", func() (bool, bool) {
		if create.finished() {
			return false, true
		}
		waiters, err := storetest.LockWaiters(context.Background(), held.tx)
		if err != nil {
			t.Fatal(err)
		}
		return waiters > 1, waiters > 1
	})
	held.release()
	testwait.Receive(t, "the create to answer", create.done)
	testwait.Receive(t, "the dismissal to answer", dismissal.done)
	if waited || create.response.Code != http.StatusCreated || dismissal.response.Code != http.StatusOK {
		t.Fatalf("the create waited for the dismissal: %t; the create: %s; the dismissal: %s; the server logged:\n%s",
			waited, create, dismissal, logged.Lines("level=ERROR"))
	}
	if cited := countRows(t, seed.database, `
		select count(*) from block_refs where to_kind = 'message' and to_id = $1
	`, seed.agent); cited != 1 {
		t.Errorf("the spec stored %d references to the thread's root, want 1", cited)
	}
}
