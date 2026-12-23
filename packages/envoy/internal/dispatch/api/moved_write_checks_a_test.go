package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedWriteCasesA are the cases of the census slice api-a: the api files named a through m,
// without the relay's.
var movedWriteCasesA = []movedWriteCase{
	{"api-a/19", openAskCheck},
	{"api-a/31", handoffCheck},
	{"api-a/45", messageEditCheck},
}

// openAskCheck: an ask opened on the issue waits for its owner, whose holder closes the issue
// meanwhile. The ask reads the issue under the lock and is refused as one on a closed issue.
func openAskCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/asks",
		map[string]any{"question": "Opened while the issue closed?"}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/19",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("asks", `select 1 from asks where issue_key = $1`, f.issue)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED asks=0",
	}
}

// handoffCheck: a session's handoff waits for the issue's owner, whose holder closes the issue
// meanwhile. The handoff reads the issue under the lock and is refused.
func handoffCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t)
	request := sessionCheckRequest(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/handoffs/implement",
		map[string]any{"actor": sessionActor(), "body": `{"done": true}`})
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/31",
		Form:   "beginHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("handoffs", `select 1 from handoffs where issue_key = $1`, f.issue)),
		Change: closingIssue(f.issue),
		Want:   "status=409 code=ISSUE_CLOSED handoffs=0",
	}
}

// messageEditCheck: alice's edit of her message waits for its issue's owner, whose holder deletes
// the message meanwhile. The edit reads the message again under the lock and refuses a deleted
// post.
func messageEditCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	f := newCheckFixture(t)
	message := createIssueMessage(t, f.handler, f.issue, map[string]any{"body": "The first wording."}, "alice")
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/messages/"+message.ID,
		map[string]any{"body": "The wording the wait delays."}, "alice")
	f.quiet(t)
	return f.database, storetest.CheckCase{
		Row:    "api-a/45",
		Form:   "beginMessageHolding",
		Lock:   heldIssueOwner(f.issue),
		Write:  f.serve(request, f.counted("edited", `select 1 from messages where id = $1 and edited_at is not null`, message.ID)),
		Change: changing(`update messages set deleted_at = now() where id = $1`, message.ID),
		Want:   "status=409 code=POST_DELETED edited=0",
	}
}
