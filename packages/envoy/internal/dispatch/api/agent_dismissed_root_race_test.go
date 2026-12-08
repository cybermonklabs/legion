package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestAPersonsOwnAgentReplyLocksTheBlockParentBeforeTheRoot(t *testing.T) {
	t.Parallel()
	f := newOwnDismissFixture(t)
	response := postAgentMessage(t, f.handler, "s1", map[string]any{"body": "Is the canary green?", "delivery": "btw"}, "alice")
	requireOwnWriteStatus(t, response, http.StatusCreated)
	root := decodeBody[model.Message](t, response)
	const paragraph = "Is it green on both hosts?"
	response = postAgentMessage(t, f.handler, "s1", map[string]any{
		"body": paragraph, "delivery": "btw", "in_reply_to": root.ID,
	}, "alice")
	requireOwnWriteStatus(t, response, http.StatusCreated)
	parent := decodeBody[model.Message](t, response)

	const parentLock = `select 1 from messages where id = $1 for no key update`
	held := holdGateRow(t, f.database, "the nested block parent", parentLock, parent.ID)
	replied := startOwnAgentReplyOn(t, f.handler, parent.ID, "b1")
	storetest.WaitForStatementBehind(t, f.database, held.tx, parentLock)

	// While the person waits at the parent, the session's lock order must still be
	// able to reach the root. NOWAIT makes a reversed order fail without a deadlock.
	var one int
	if err := held.tx.QueryRow(t.Context(), `select 1 from messages where id = $1 for key share nowait`, root.ID).Scan(&one); err != nil {
		t.Fatalf("the root must still accept a session's key-share lock while the person waits at the parent: %v", err)
	}
	writeAgentReply(t, held.tx, parent.ID, "session", "s1", databaseNow(t, held.tx))
	held.commit(t)

	response = testwait.Receive(t, "the own block reply to answer", replied)
	requireOwnWriteStatus(t, response, http.StatusCreated)
	written := decodeBody[model.Message](t, response)
	requireReplyBlock(t, "the own reply", written.ReplyBlock, &model.ReplyBlock{
		Node: "message/" + parent.ID + "#b1", BlockID: "b1", Text: paragraph,
	})
	requireOwnDismissal(t, f, ownWrite{person: "alice", rootID: root.ID, at: written.CreatedAt, agent: true})
}

func startOwnAgentReply(t *testing.T, handler http.Handler, parent string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return startOwnAgentReplyOn(t, handler, parent, "")
}

func startOwnAgentReplyOn(t *testing.T, handler http.Handler, parent, block string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	input := map[string]any{"body": "Thanks, that settles it.", "delivery": "btw", "in_reply_to": parent}
	if block != "" {
		input["in_reply_to_block"] = block
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/agents/s1/messages", input, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(t.Context()))
		answered <- response
	}()
	return answered
}
