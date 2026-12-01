package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// insertEditBody is the body of an edit that appends a paragraph, which changes the document, so
// the edit writes a version and reads its write advice in its transaction (applyEdits).
func insertEditBody(markdown string) map[string]any {
	body := insertAtEnd(markdown)
	body["actor"] = sessionActor()
	return body
}

// A write whose transaction's connection is closed under it before its COMMIT committed nothing:
// Postgres rolls back the transaction of a backend that ends. It is answered 503 DATABASE_BUSY
// with Retry-After (store.ConnectionLost), and never 500 INTERNAL, which told the client nothing
// to do and the operator that a handler had failed. The edit's backend is ended with
// pg_terminate_backend from inside the edit's transaction, at its write advice's first query
// (server.adviceQueryHook, which runs on a savepoint of that transaction): the advice's read
// meets Postgres's FATAL, and pgconn refuses every later call on the connection `conn closed`
// (pgconn.ErrConnClosed), the edit's commit among them.
func TestAnEditWhoseBackendIsTerminatedBeforeItsCommitIsRefusedDatabaseBusy(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	var editing, terminated atomic.Bool
	served.adviceQueryHook = func(ctx context.Context, q pgx.Tx, query string) error {
		if query != "session_writes_since_human" || !editing.Load() || terminated.Swap(true) {
			return nil
		}
		var backend int32
		if err := q.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Errorf("read the edit's backend: %v", err)
			return nil
		}
		var ended bool
		if err := database.Pool.QueryRow(context.Background(), `select pg_terminate_backend($1, 5000)`, backend).Scan(&ended); err != nil || !ended {
			t.Errorf("terminate the edit's backend %d: ended=%v err=%v", backend, ended, err)
		}
		return nil
	}
	issue := createInteractionIssue(t, handler, "TEST", "The edit's backend is terminated", "Before.")

	editing.Store(true)
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits",
		insertEditBody("Written as its backend is terminated."))

	if !terminated.Load() {
		t.Fatal("the edit never reached its write advice, so its backend was never terminated")
	}
	assertDatabaseBusy(t, response.Result())
	if versions := specVersionCount(t, database, issue.PrimaryArtifactID); versions != 1 {
		t.Fatalf("the document holds %d versions, want the seeded one alone: the refused edit committed", versions)
	}
}

// A read whose connection ends under it - Postgres ending its session, as a restart or a failover
// does - committed nothing, so it is answered as every read the database did not serve is: 503
// DATABASE_BUSY with Retry-After: 1 and Cache-Control: no-store (store.ConnectionLost), never 500
// INTERNAL. The read's statement is held behind a lock the test takes on issues, from a connection
// of its own, and its backend is ended with pg_terminate_backend while it waits there.
func TestAReadWhoseBackendIsTerminatedIsRefusedDatabaseBusy(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "The read's backend is terminated", "Before.")
	ctx := context.Background()
	locker, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect the table locker: %v", err)
	}
	t.Cleanup(func() { _ = locker.Close(context.Background()) })
	holder, err := locker.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the table lock: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table issues in access exclusive mode`); err != nil {
		t.Fatalf("lock issues: %v", err)
	}

	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	for _, backend := range requestBackendsBehind(t, database, holder) {
		var ended bool
		if err := database.Pool.QueryRow(ctx, `select pg_terminate_backend($1, 5000)`, backend).Scan(&ended); err != nil || !ended {
			t.Fatalf("terminate the read's backend %d: ended=%v err=%v", backend, ended, err)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release issues: %v", err)
	}
	assertDatabaseBusy(t, awaitResponse(t, answered).Result())
}

// requestBackendsBehind waits until a backend of the request pool queues behind a lock holder's
// transaction owns (storetest.QueuedBehind), and answers every one that does then.
func requestBackendsBehind(t *testing.T, database *store.Store, holder pgx.Tx) []uint32 {
	t.Helper()
	return testwait.Until(t, "a backend of the request pool to queue behind the held lock (the backends queued)", func() ([]uint32, bool) {
		rows, err := database.Pool.Query(context.Background(), `
			select pid from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and application_name = $1
		`, "dispatch-"+store.RequestsPool)
		if err != nil {
			t.Fatalf("read the request pool's backends: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the request pool's backends: %v", err)
		}
		var queued []uint32
		for _, pid := range pids {
			behind, err := storetest.QueuedBehind(context.Background(), holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if behind {
				queued = append(queued, pid)
			}
		}
		return queued, len(queued) > 0
	})
}

// A write whose connection ends under its COMMIT may have committed: the server sent the COMMIT,
// and nothing it holds says whether Postgres applied it before the session ended. It stays 500
// COMMIT_OUTCOME_UNKNOWN with no Retry-After (store.ErrCommitTimeout), never the retryable 503 a
// connection lost before the COMMIT is answered with: a client that sent it again could write
// twice. The COMMIT is held at the test's lock (holdCommits), and its backend is ended with
// pg_terminate_backend while it waits there.
func TestAnEditWhoseBackendIsTerminatedDuringItsCommitIsAnOutcomeNobodyKnows(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "The edit's backend is terminated at its COMMIT", "Before.")
	release := holdCommits(t, database)

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits",
			insertEditBody("Written as its COMMIT's backend is terminated."))
	}()
	waitForHeldCommit(t, database)
	var backend int32
	var ended bool
	if err := database.Pool.QueryRow(context.Background(), `
		select pid, pg_terminate_backend(pid, 5000) from pg_stat_activity
		where datname = current_database() and lower(query) = 'commit' and wait_event = 'advisory' and application_name = $1
	`, "dispatch-"+store.RequestsPool).Scan(&backend, &ended); err != nil || !ended {
		t.Fatalf("terminate the COMMIT's backend %d: ended=%v err=%v", backend, ended, err)
	}
	release()
	assertOutcomeUnknown(t, awaitResponse(t, answered).Result())
}

// holdCommitsLockKey is the advisory lock the commit-holding trigger waits on.
const holdCommitsLockKey = 592001

// holdCommits makes every commit that wrote a document version wait at its commit for an advisory
// lock the test holds, until the returned release runs: a deferred constraint trigger runs when
// its transaction commits, so the commit itself is what waits. A browser's own update appends no
// version, so the room's persistence of it never waits. The test's end releases the lock too.
func holdCommits(t *testing.T, database *store.Store) func() {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create function hold_commit_for_test() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(592001);
			return null;
		end $$;
		create constraint trigger hold_commit_for_test after insert on artifact_versions
			deferrable initially deferred for each row execute function hold_commit_for_test();
	`); err != nil {
		t.Fatalf("create the commit-holding trigger: %v", err)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect the commit holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, holdCommitsLockKey); err != nil {
		t.Fatalf("take the commit-holding lock: %v", err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_, _ = holder.Exec(context.Background(), `select pg_advisory_unlock($1)`, holdCommitsLockKey)
		}
	}
	t.Cleanup(release)
	return release
}

// waitForHeldCommit returns once a commit waits on holdCommits' lock.
func waitForHeldCommit(t *testing.T, database *store.Store) {
	t.Helper()
	waitUntil(t, "a commit waiting on the held lock", func() bool {
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'
				and lower(query) = 'commit'
		`).Scan(&waiting); err != nil {
			t.Fatalf("look for the held commit: %v", err)
		}
		return waiting > 0
	})
}
