package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// meaningHoldPast is how long a holder keeps the lock a meaning vector write would wait for: past
// the five seconds no transaction of Dispatch may stay open.
const meaningHoldPast = 6 * time.Second

// sampleTransactionAge samples, every 50 ms until stop is called, how long backend pid of
// database's database has had its transaction open, and answers the longest it saw.
func sampleTransactionAge(t *testing.T, database *store.Store, pid uint32) (stop func() time.Duration) {
	t.Helper()
	done := make(chan struct{})
	var mu sync.Mutex
	var oldest time.Duration
	var sampled sync.WaitGroup
	sampled.Add(1)
	go func() {
		defer sampled.Done()
		for {
			var seconds float64
			if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(extract(epoch from clock_timestamp() - xact_start)), 0)::float8
				from pg_stat_activity where datname = current_database() and pid = $1 and xact_start is not null and state <> 'idle'`,
				int32(pid)).Scan(&seconds); err == nil {
				mu.Lock()
				oldest = max(oldest, time.Duration(seconds*float64(time.Second)))
				mu.Unlock()
			}
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	return func() time.Duration {
		close(done)
		sampled.Wait()
		mu.Lock()
		defer mu.Unlock()
		return oldest
	}
}

// An owner repair of a build before 20261215120225 holds an issue's embeddings row FOR SHARE for
// its whole transaction. While one holds it 6 s, a PATCH of the issue's title, whose trigger
// upserts that row, keeps no transaction open five seconds or more, and writes the title once the
// row is free.
func TestAnIssueTitleWriteWaitsInNoTransactionForAnOwnerRepairsRow(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "MVTW", "Before the repair", "A spec.\n")
	callStore, pid := oneConnectionStore(t, deps)
	callDeps := deps
	callDeps.Store = callStore
	callHandler := http.NewServeMux()
	testcleanup.Add(t, Register(callHandler, t.Context(), callDeps).Wait)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the repair's stand-in: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from embeddings where kind = 'issue' and id = $1 for share`, issue.Key); err != nil {
		t.Fatalf("hold the issue's embeddings row FOR SHARE: %v", err)
	}
	stop := sampleTransactionAge(t, database, pid)
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"title": "After the repair"}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the PATCH answered %d before it queued behind the held row: %s", response.Code, response.Body.String())
	}
	testwait.Span(t, meaningHoldPast, "the repair's stand-in holds the issue's embeddings row this long, past a transaction's bound, the stimulus the PATCH's transactions are measured against; nothing of the PATCH shows the hold has lasted it")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the row: %v", err)
	}
	response := testwait.Receive(t, "the PATCH once the row is free", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the PATCH answered %d: %s", response.Code, response.Body.String())
	}
	if oldest := stop(); oldest >= 5*time.Second {
		t.Fatalf("the PATCH's transaction stayed open %s while the row was held %s, want under 5 s", oldest, meaningHoldPast)
	} else {
		t.Logf("the PATCH's longest transaction was open %s while the row was held %s", oldest, meaningHoldPast)
	}
}
