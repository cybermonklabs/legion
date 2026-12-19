package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An issue's PATCH is a write transaction of the API, so while its transaction is open it holds one
// slot of the write limit, as every transaction server.begin opens does
// (TestEachTransactionOfARequestHoldsOneSlotAndGivesItBackOnce). A burst of issue writes that wait
// on one issue's owner lock then holds at most apiWriteLimit of the pool's connections, and the
// write past them is refused SERVICE_BUSY. Without its slot, such a burst holds every connection of
// the pool, and a read of another issue waits with them.
//
// The PATCH waits on the issue's owner lock, which the test holds from a second connection, so its
// transaction is open while the slots are counted. The test waits for a backend to wait on an
// owner lock (storetest.AwaitOwnerLockWaiter), not for any backend to wait on any lock, since other
// work can wait on other locks of the database. And the server settles no room during the test
// (settle: time.Hour), since the settlement of the spec room the issue's create seeds takes the
// same owner lock and holds no slot of the write limit. So the one backend waiting on an owner lock
// is the PATCH, and the wait ends only once the PATCH has opened its transaction.
func TestAnIssuePatchHoldsASlotOfTheWriteLimitWhileItsTransactionIsOpen(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createTestIssue(t, handler, "PATCHSLOT", "A write behind its owner's lock")
	holder := holdIssueOwnerLock(t, database, issue)
	responses := make(chan *httptest.ResponseRecorder, 1)
	serveInBackground(t, handler, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]string{"title": "renamed while the owner's lock is held"}, "alice"), responses)
	if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, "the issue's PATCH", responses); answered {
		t.Fatalf("the issue's PATCH was answered %d %s before it waited on the issue's owner lock", early.Code, early.Body.String())
	}
	if free := freeWriteSlots(&served.writes); free != apiWriteLimit-1 {
		t.Errorf("an issue PATCH waiting on its owner's lock holds %d of the %d slots of the write limit, want exactly one",
			apiWriteLimit-free, apiWriteLimit)
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let the issue's owner lock go: %v", err)
	}
	if response := awaitAnswer(t, responses, "the issue's PATCH"); response.Code != http.StatusOK {
		t.Fatalf("the issue's PATCH was answered %d %s once its owner's lock was let go, want 200",
			response.Code, response.Body.String())
	}
	if free := freeWriteSlots(&served.writes); free != apiWriteLimit {
		t.Fatalf("once the issue's PATCH has answered, the limit has %d of its %d slots free, want all of them",
			free, apiWriteLimit)
	}
}
