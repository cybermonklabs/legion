package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestRouteOwnerWaitsStayOutsideTheirTransactions holds the issue owner a route's transaction takes
// first in another session for storetest.HeldWaitSpan once the route's backend queues behind it:
// a pointer write that asserts no prevented_by (writeReasoningPointer's lock, held by
// writePointer), and a create naming a GitHub issue Dispatch already holds, answered with that
// issue (respondWithExistingExternalIssue). Each route waits on the hold's statement with no
// transaction of its own older than storetest.HeldWaitTransactionBound, and once the lock is given
// back answers as it does with no holder. The create only reads under the issue's owner, and its
// witness is that read: its SELECT of issues in another virtualtransaction than its waits, ended
// by its commit, with no write in it (storetest.HeldWaitLock.ReadingOnly); the related check it
// records after that commit is no witness.
func TestRouteOwnerWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold longer than 5 s.
	for _, row := range []struct {
		name  string
		ready func(*testing.T) lockedItemWrite
		read  string
	}{
		{"pointers/writePointer", readyHeldPointerRetarget, ""},
		{"issue-create/respondWithExistingExternalIssue", readyHeldExistingExternalIssue, "api.respondWithExistingExternalIssue"},
	} {
		t.Run(row.name, func(t *testing.T) {
			write := row.ready(t)
			lock := storetest.HeldOwner(write.owner, store.OwnerHoldStatement)
			if row.read != "" {
				lock = lock.ReadingOnly(row.read)
			}
			_, samples := storetest.HoldPastTries(t, write.database, write.pid, lock, write.call)
			samples.RequireOutside(t, store.OwnerHoldStatement)
			if read := samples.Transactions; row.read != "" && (read == nil || !strings.Contains(read.ReadQuery, "select status from issues where key")) {
				t.Fatalf("the create's read witness = %+v, want its SELECT of the existing issue's status", read)
			}
			write.wrote(t)
		})
	}
}

// readyHeldPointerRetarget drives POST .../nodes/{id}/pointers retargeting a lens's has_kind, as
// the transaction recipe drives it, which answers 200 and moves the lens's kind.
func readyHeldPointerRetarget(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "A pointer behind an owner", "A spec.\n")
	invoked := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/lenses",
		map[string]any{"on": "dispatch://" + fixture.issueKey + "/spec", "kind": "trade-off"}, "alice")
	if invoked.Code != http.StatusCreated {
		t.Fatalf("invoke a trade-off lens on the spec: status=%d body=%s", invoked.Code, invoked.Body.String())
	}
	lens := decodeBody[lensInvoked](t, invoked)
	return fixture.routeWrite(t, "the lens's retargeted kind", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+nodePath("lens/"+lens.ID, "pointers"), map[string]any{
			"kind": graphstore.TupleHasKind, "action": pointerRetarget, "from": "trade-off", "to": "botec",
		}, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("retarget the lens's kind after the hold: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if got := farEnds(t, fixture.database, graphstore.KindLens, lens.ID, graphstore.TupleHasKind); !slices.Equal(got, []string{"lens_kind/botec"}) {
			t.Fatalf("the lens holds has_kind %v after the retarget, want botec alone", got)
		}
	})
}

// readyHeldExistingExternalIssue drives a second POST /api/v1/issues naming the GitHub issue a
// first one imported, which answers 200 with the issue the first created and creates nothing.
// The owner held is that issue's.
func readyHeldExistingExternalIssue(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{settle: time.Hour}, "An issue beside an import", "A spec.\n")
	body := map[string]string{"external": "owner/repo#12", "project": "LOCK", "title": "Tracked upstream"}
	first := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("import the GitHub issue: status=%d body=%s", first.Code, first.Body.String())
	}
	imported := decodeBody[model.Issue](t, first).Key
	write := fixture.routeWrite(t, "the answer naming the imported issue", func(handler http.Handler) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
	}, func(t *testing.T, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK {
			t.Fatalf("import the GitHub issue again after the hold: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if key := decodeBody[model.Issue](t, answer).Key; key != imported {
			t.Fatalf("the second import answers %s, want the imported %s", key, imported)
		}
		if rows := countRows(t, fixture.database, `select count(*) from issue_external_links where kind = 'github_issue'`); rows != 1 {
			t.Fatalf("the GitHub issue has %d links, want the first import's alone", rows)
		}
	})
	write.owner = store.IssueOwner(imported)
	return write
}
