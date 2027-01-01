//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
)

func NextIssueKey(t testing.TB, database *store.Store, project string) string {
	t.Helper()
	var next int64
	if err := database.Pool.QueryRow(context.Background(), `select next_number from projects where key = $1`, project).Scan(&next); err != nil {
		t.Fatalf("read %s's next issue number: %v", project, err)
	}
	for ; ; next++ {
		key := fmt.Sprintf("%s-%d", project, next)
		var taken bool
		if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from issues where key = $1)`, key).Scan(&taken); err != nil {
			t.Fatalf("read whether %s is an issue: %v", key, err)
		}
		if !taken {
			return key
		}
	}
}

func HoldKeyOwner(t *testing.T, database *store.Store, key string) *lockstep.Hold {
	t.Helper()
	return lockstep.HoldOwner(t, database, &lockstep.Hold{Name: key + "'s owner lock"}, store.IssueOwner(key))
}

func AnsweredAtOnce[B storetest.BackendPID](t *testing.T, hold *lockstep.Hold, handler http.Handler, pid B, request *http.Request, what string) *httptest.ResponseRecorder {
	t.Helper()
	answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, StartResultRequest(handler, request))
	if !early {
		t.Fatalf("%s queued behind %s, want its answer at once", what, hold.Name)
	}
	return answer
}
