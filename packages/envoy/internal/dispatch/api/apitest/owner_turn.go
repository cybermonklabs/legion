//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func HoldIssueElsewhere(t *testing.T, database *store.Store, keys ...string) *lockstep.Hold {
	t.Helper()
	owners := make([]store.Owner, len(keys))
	for index, key := range keys {
		owners[index] = store.IssueOwner(key)
	}
	return holdElsewhere(t, database, owners...)
}

func holdElsewhere(t *testing.T, database *store.Store, owners ...store.Owner) *lockstep.Hold {
	t.Helper()
	hold := &lockstep.Hold{Name: fmt.Sprintf("the locks of %v in another process", owners), Step: lockstep.StepOwner}
	lockstep.Begin(t, database, hold)
	if err := storetest.LetSitIdle(context.Background(), hold.Tx); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(context.Background(), hold.Tx, owners...); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
	return hold
}

// StartBehind sends request to a server that RequestTracer traces, and answers once one of the
// request's own connections waits behind hold. Another lock wait in the database is no sign that the
// request has come to hold: the server's own work waits for locks too, and so does an admission.
func StartBehind(t *testing.T, handler http.Handler, request *http.Request, hold *lockstep.Hold) <-chan *httptest.ResponseRecorder {
	t.Helper()
	trace, reading := &RequestTrace{}, testwait.ReadingContext(t)
	answer := StartResultRequest(handler, request.WithContext(context.WithValue(request.Context(), RequestTraceKey{}, trace)))
	testwait.UntilPolling(t, 5*time.Millisecond, "the request to wait behind "+hold.Name+" (the connections it has used)", func() (map[uint32]bool, bool) {
		used := map[uint32]bool{}
		for _, statement := range trace.Read() {
			used[statement.Conn.PgConn().PID()] = true
		}
		for pid := range used {
			queued, err := storetest.QueuedBehind(reading, hold.Tx, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return used, true
			}
		}
		return used, false
	})
	return answer
}

func CommentsNamed(t *testing.T, database *store.Store, issue, body string) int {
	t.Helper()
	var stored int
	if err := database.Pool.QueryRow(testwait.ReadingContext(t),
		`select count(*) from comments where issue_key = $1 and body = $2`, issue, body).Scan(&stored); err != nil {
		t.Fatalf("count the comments of %s: %v", issue, err)
	}
	return stored
}
