//go:build pr6769_6820

// These schedules need tree-mode dependency locks and the runner of write attempts. Keep them
// behind this build tag until both are available. Each sends one request through the real
// runner, whose private write-attempt trace proves whether it waited or retried.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// beginMarkedReparentHolding takes the exclusive tree lock and shared projection key that a
// marked reparent retains, then recomputes key's row. An unchanged recompute holds the row too.
func beginMarkedReparentHolding(t *testing.T, database *store.Store, root, key string) pgx.Tx {
	t.Helper()
	ctx := t.Context()
	r, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Rollback(context.Background()) })
	if err := lockTree(ctx, r, root, treeExclusive); err != nil {
		t.Fatalf("hold the reparent's tree: %v", err)
	}
	if _, err := r.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks', 'tree', true)`); err != nil {
		t.Fatalf("mark the reparent for tree mode: %v", err)
	}
	if _, err := r.Exec(ctx, `select public.issue_resolved_recompute(array[$1]::text[], false)`, key); err != nil {
		t.Fatalf("the reparent's recompute of %s: %v", key, err)
	}
	return r
}

// writeAfterFirstCopyRefusal releases the held row at the runner's between-attempt seam, after
// the first handler returned and its transaction rolled back, before any next attempt starts.
// It never resends the request or relies on winning a race against the runner's random backoff.
func writeAfterFirstCopyRefusal(t *testing.T, handler http.Handler, served *server, held pgx.Tx, method, path string, body any) {
	t.Helper()
	var releaseErr error
	retries := 0
	served.writeAttemptDelay = func() time.Duration {
		retries++
		if retries == 1 {
			releaseErr = held.Commit(t.Context())
		}
		return 0
	}
	response := dispatchRequest(t, handler, method, path, body, "alice")
	attempts := readTestAttempts(t, handler, method, path)
	if releaseErr != nil {
		t.Fatalf("release the row after the first attempt rolled back: %v", releaseErr)
	}
	if response.Code != http.StatusOK || retries == 0 || len(attempts) < 2 || len(attempts) > 3 {
		t.Fatalf("one request answered %d %s after %d retries; attempts %+v, want 200 within 3 attempts", response.Code, response.Body, retries, attempts)
	}
	if attempts[0].SQLState != "40001" || attempts[0].Status != http.StatusServiceUnavailable || attempts[len(attempts)-1].Status != http.StatusOK {
		t.Fatalf("attempts %+v, want first refused with 40001 at 503 and a later one committed", attempts)
	}
	for _, attempt := range attempts {
		if attempt.SQLState == "40P01" || attempt.Status == http.StatusInternalServerError || attempt.RequestID != attempts[0].RequestID {
			t.Fatalf("deadlock, server error or client resend in attempts %+v", attempts)
		}
	}
}

// A move into equal ranks rewrites a run. The held run issue is a later copy, so the first
// attempt refuses with 40001; once the holder commits, a later attempt commits the whole move.
func TestAMoveBetweenEqualRanksBesideAMarkedReparentCommitsThroughTheRunner(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, documentClock: clocktest.Held()})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "RUN")
	x, y := viewIssue(t, handler, "RUN", "Run neighbour", "alice"), viewIssue(t, handler, "RUN", "Run first", "alice")
	z, m := viewIssue(t, handler, "RUN", "Run second", "alice"), viewIssue(t, handler, "RUN", "Moved", "alice")
	seedExec(t, database, "equal ranks", `update issues set rank = 'M', created_at = '2026-01-01'::timestamptz + number * interval '1 second' where key = any($1)`, []string{x, y, z})
	r := beginMarkedReparentHolding(t, database, y, y)
	writeAfterFirstCopyRefusal(t, handler, served, r, http.MethodPatch, "/api/v2/issues/"+m,
		map[string]any{"rank": map[string]string{"after": x, "before": y}})
	if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
		t.Fatalf("the copies of %v differ from their sources", differ)
	}
}

func TestAPriorityMoveBesideAMarkedReparentCommitsThroughTheRunner(t *testing.T) {
	t.Parallel()
	t.Run("wait at the tree before any projection write", func(t *testing.T) {
		handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, documentClock: clocktest.Held()})
		seedPeople(t, database, "alice")
		createTestProject(t, handler, "PMOV")
		root := viewIssue(t, handler, "PMOV", "The moved root", "alice")
		child := createdIssue(t, "child", createIssueUnder(t, handler, "PMOV", "The held child", root, nil)).Key
		createdIssue(t, "grandchild", createIssueUnder(t, handler, "PMOV", "An inheriting grandchild", child, nil))
		callHandler, callPID := oneConnectionHandler(t, deps)
		r := beginMarkedReparentHolding(t, database, root, child)
		path := "/api/v2/issues/" + root
		request := newDispatchRequest(t, http.MethodPatch, path, map[string]any{"priority": 2}, "alice")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			callHandler.ServeHTTP(response, request)
			answered <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, r, callPID, answered); early {
			t.Fatalf("the priority move answered before queuing at the tree: %d %s", response.Code, response.Body)
		}
		// Match this request's ungranted exclusive advisory lock to the holder's tree key.
		// A recompute or copy writer would also hold RowExclusiveLock on issue_resolved.
		var treeWait, projectionWrite bool
		if err := r.QueryRow(t.Context(), `
			select exists (
				select from pg_locks w join pg_locks h
				  on (h.locktype, h.database, h.classid, h.objid, h.objsubid)
				   = (w.locktype, w.database, w.classid, w.objid, w.objsubid)
				where w.database = (select oid from pg_database where datname = current_database())
				  and w.pid = $1 and not w.granted and w.locktype = 'advisory' and w.mode = 'ExclusiveLock'
				  and h.pid = pg_backend_pid() and h.granted and h.objid = hashtext($2)::oid
			), exists (
				select from pg_locks where pid = $1
				  and database = (select oid from pg_database where datname = current_database())
				  and relation = 'issue_resolved'::regclass and granted and mode = 'RowExclusiveLock'
			)`, int32(callPID), root).Scan(&treeWait, &projectionWrite); err != nil {
			t.Fatal(err)
		}
		if !treeWait || projectionWrite {
			t.Fatalf("before the reparent's release: tree wait %t, projection write %t; want true, false", treeWait, projectionWrite)
		}
		if err := r.Commit(t.Context()); err != nil {
			t.Fatalf("the reparent's commit: %v", err)
		}
		response := testwait.Receive(t, "the priority move after the tree is released", answered)
		attempts := readTestAttempts(t, callHandler, http.MethodPatch, path)
		if response.Code != http.StatusOK || len(attempts) != 1 || attempts[0].Status != http.StatusOK || attempts[0].SQLState != "" {
			t.Fatalf("priority move answered %d %s; attempts %+v, want one committed attempt with no refusal", response.Code, response.Body, attempts)
		}
		if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
			t.Fatalf("the copies of %v differ from their sources", differ)
		}
	})
	t.Run("priority and status retry after the outside parent row is released", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, documentClock: clocktest.Held()})
		seedPeople(t, database, "alice")
		createTestProject(t, handler, "PSTAT")
		parent, child, grandchild := seedPriorityStatusCopyIssues(t, handler, "PSTAT")
		held := holdUnmarkedIssueResolvedRow(t, database, parent)
		writeAfterFirstCopyRefusal(t, handler, served, held, http.MethodPatch, "/api/v2/issues/"+child,
			map[string]any{"priority": 2, "status": "in_progress"})
		var priority *int
		var status string
		if err := database.Pool.QueryRow(t.Context(), `select priority, status from issues where key = $1`, child).Scan(&priority, &status); err != nil || priority == nil || *priority != 2 || status != "in_progress" {
			t.Fatalf("the PATCH left priority %v, status %q (%v), want 2 and in_progress", priority, status, err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select priority from issue_resolved where issue_key = $1`, grandchild).Scan(&priority); err != nil || priority == nil || *priority != 2 {
			t.Fatalf("the grandchild resolves priority %v (%v), want 2", priority, err)
		}
		if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
			t.Fatalf("the copies of %v differ from their sources", differ)
		}
	})
}
