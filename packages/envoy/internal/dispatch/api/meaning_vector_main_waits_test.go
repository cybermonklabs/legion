package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// A PATCH of an issue's title writes no embeddings row that holds a vector: its trigger
// (embeddings_enqueue_issue) records the issue in embeddings_issue_owed, which the queue embeds in a
// transaction of its own. So while an owner repair of a build before 20261215120225 holds the
// issue's embeddings row and the fill holds its meaning vector owner key, the PATCH answers at once,
// leaves the row's version as it was (xmin and ctid), and owes the issue.
func TestAnIssueTitleWriteWaitsForNoHeldEmbeddingsRowAndOwesTheIssue(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "MVTW", "Before the repair", "A spec.\n")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
		embedded_hash = content_hash, model = 'first', embedded_at = now() where kind = 'issue' and id = $1`, issue.Key); err != nil {
		t.Fatalf("give the issue's embeddings row a vector: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from embeddings_issue_owed where issue_key = $1`, issue.Key); err != nil {
		t.Fatalf("clear the issue's owed row: %v", err)
	}
	var before string
	if err := database.Pool.QueryRow(ctx, `select xmin::text || ctid::text from embeddings where kind = 'issue' and id = $1`, issue.Key).Scan(&before); err != nil {
		t.Fatalf("read the issue's embeddings row: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from embeddings where kind = 'issue' and id = $1 for share`, issue.Key); err != nil {
		t.Fatalf("hold the issue's embeddings row FOR SHARE: %v", err)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('meaning_vectors:issue/' || $1::text, 0))`, issue.Key); err != nil {
		t.Fatalf("hold the issue's meaning vector owner key: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"title": "After the repair"}, "alice"))
		answered <- response
	}()
	response := testwait.Receive(t, "the PATCH while the holder holds the issue's embeddings row and owner key", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the PATCH answered %d: %s", response.Code, response.Body.String())
	}
	var after string
	var owed bool
	if err := database.Pool.QueryRow(ctx, `select xmin::text || ctid::text, exists (select 1 from embeddings_issue_owed where issue_key = $1)
		from embeddings where kind = 'issue' and id = $1`, issue.Key).Scan(&after, &owed); err != nil {
		t.Fatalf("read the issue's embeddings row after the PATCH: %v", err)
	}
	if after != before {
		t.Errorf("the PATCH rewrote the issue's vector-bearing embeddings row (%s -> %s)", before, after)
	}
	if !owed {
		t.Error("the PATCH left the issue not owed its new title's embedding")
	}
}
