package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first session reply holds the root for key share in its clear trigger, but is
// not visible to the person's reply yet. Her write must wait at the root, not at its
// insert, and test eligibility on a later snapshot that can see the session reply.
func TestAPersonsOwnAgentReplyWaitsAtTheRootWhileAnOlderReplyHoldsItForKeyShare(t *testing.T) {
	t.Parallel()
	f := newOwnDismissFixture(t)
	response := postAgentMessage(t, f.handler, "s1", map[string]any{"body": "Is the canary green?", "delivery": "btw"}, "alice")
	requireOwnWriteStatus(t, response, http.StatusCreated)
	root := decodeBody[model.Message](t, response)
	held := beginGateHold(t, f.database, "the session's first reply, before commit")
	older := writeAgentReply(t, held.tx, root.ID, "session", "s1", databaseNow(t, held.tx))

	replied := startOwnAgentReply(t, f.handler, root.ID)
	pid := storetest.WaitForStatementBehind(t, f.database, held.tx, ownAgentDismissalLockRoot)
	var marksLocked bool
	if err := held.tx.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks where pid = $1 and locktype = 'advisory' and mode = 'ShareLock'
			and classid = $2::oid and objid = hashtext('alice')::oid and objsubid = 2 and granted
		)`, pid, uint32(personMarksLockNamespace)).Scan(&marksLocked); err != nil || !marksLocked {
		t.Fatalf("backend %d holds the shared person marks lock while it waits at the root = %t (err %v)", pid, marksLocked, err)
	}
	held.commit(t)

	response = testwait.Receive(t, "the own reply to answer", replied)
	requireOwnWriteStatus(t, response, http.StatusCreated)
	written := decodeBody[model.Message](t, response)
	requireOwnDismissal(t, f, ownWrite{person: "alice", rootID: root.ID, at: written.CreatedAt, agent: true})
	var read bool
	if err := f.database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from user_agent_reply_read where login = 'alice' and session_id = 's1' and reply_id = $1)
	`, older).Scan(&read); err != nil || !read {
		t.Errorf("the session reply that committed while alice waited was marked read = %t (err %v), want true", read, err)
	}
}

func startOwnAgentReply(t *testing.T, handler http.Handler, parent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": "Thanks, that settles it.", "delivery": "btw", "in_reply_to": parent,
	}, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(t.Context()))
		answered <- response
	}()
	return answered
}
