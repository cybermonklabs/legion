//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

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
	return HoldElsewhere(t, database, owners...)
}

// HoldElsewhere holds the locks of owners in a transaction of its own, as another process would, until the test releases it.
func HoldElsewhere(t *testing.T, database *store.Store, owners ...store.Owner) *lockstep.Hold {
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
// request has come to hold: the server's own work waits for locks too, and so does an admission. A
// request answered before it waits fails the test.
func StartBehind(t *testing.T, handler http.Handler, request *http.Request, hold *lockstep.Hold) <-chan *httptest.ResponseRecorder {
	t.Helper()
	trace, reading := &RequestTrace{}, testwait.ReadingContext(t)
	answer := StartResultRequest(handler, request.WithContext(context.WithValue(request.Context(), RequestTraceKey{}, trace)))
	testwait.UntilBeforeAnswer(t, "one of its connections waited behind "+hold.Name, "the request", answer, func() ([]uint32, bool) {
		var used []uint32
		for _, statement := range trace.Read() {
			used = append(used, statement.Conn.PgConn().PID())
		}
		slices.Sort(used)
		used = slices.Compact(used)
		queued, err := storetest.QueuedAmong(reading, hold.Tx, used)
		if err != nil {
			t.Fatal(err)
		}
		return used, len(queued) != 0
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
