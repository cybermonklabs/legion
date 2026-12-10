//go:build pr6769_6820

// Cycle cases three and four of plan v94's agreed lock order, written for the head that carries
// both #6769 (INFRA-7305: tree mode, whose marked reparents these cases need, at ce22b811) and
// #6820 (INFRA-7304: the runner of write attempts, writeAttempts, and its private trace of each
// attempt, GET /_test/write-attempts, read here through #6820's readTestAttempts, at 0b6528643a).
// Neither is on this branch, so the file builds only with the tag pr6769_6820: on a scratch merge
// of both heads before they merge (go test -tags pr6769_6820), and the merge that brings the second
// of them into this branch deletes the build constraint above, after which the cases run in every
// suite. Each drives the real runner: no repeated request stands in for it.

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// beginMarkedReparentHolding begins R, a transaction marked for tree mode as #6769's
// markDependencyLocks marks a reparent, whose recompute of key's row of issue_resolved holds that
// row, as a marked reparent's issue_resolved_recompute holds each row of its subtree (its upsert
// locks a row it leaves unchanged too). R holds the priority_members key shared, beside the writes'
// commits.
func beginMarkedReparentHolding(t *testing.T, database *store.Store, key string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	r, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Rollback(context.Background()) })
	if _, err := r.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks', 'tree', true)`); err != nil {
		t.Fatalf("mark R for tree mode: %v", err)
	}
	if _, err := r.Exec(ctx, `select public.issue_resolved_recompute(array[$1]::text[], false)`, key); err != nil {
		t.Fatalf("R's recompute of %s: %v", key, err)
	}
	return r
}

// writeBesideMarkedReparent sends the write method path body as alice through handler, the
// server's routes and so #6820's runner, while R holds a row the write's copy writers take; once
// the write's first attempt has ended refused, or its backend waits on a lock, it commits R. It
// answers the write's answer and the runner's attempts, and fails the test on any 40P01.
func writeBesideMarkedReparent(t *testing.T, handler http.Handler, database *store.Store, r pgx.Tx, method, path string, body any) (*httptest.ResponseRecorder, []writeAttemptTrace) {
	t.Helper()
	ctx := context.Background()
	request := newDispatchRequest(t, method, path, body, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	rPID := r.Conn().PgConn().PID()
	testwait.Until(t, "the write's first attempt to end refused, or the write to wait on a lock", func() (string, bool) {
		if len(answered) == 1 {
			return "answered", true
		}
		attempts := readTestAttempts(t, handler, method, path)
		if len(attempts) > 0 {
			return fmt.Sprint(attempts), true
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity
			               where datname = current_database() and pid <> $1 and wait_event_type = 'Lock')`, int32(rPID)).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return "neither", waiting
	})
	if err := r.Commit(ctx); err != nil {
		t.Fatalf("R's commit: %v", err)
	}
	response := testwait.Receive(t, "the write's answer once R committed", answered)
	attempts := readTestAttempts(t, handler, method, path)
	for _, attempt := range attempts {
		if attempt.SQLState == "40P01" {
			t.Fatalf("attempt %d of %s %s ended in 40P01: %+v", attempt.Attempt, method, path, attempts)
		}
	}
	return response, attempts
}

// TestAMoveBetweenEqualRanksBesideAMarkedReparentCommitsThroughTheRunner is the third cycle case:
// a move between equal ranks rewrites a run of issues in one transaction (rankorder.WriteRun),
// while a marked reparent's recompute R holds the row of issue_resolved of one of the run's issues.
// The move's first copy write is its own issue's, which takes its row; its copy write of the held
// run issue is a later one, which issue_resolved_copy_lock refuses with 40001 rather than wait, so
// the first attempt ends refused and R commits; #6820's runner runs the move again as a new
// attempt, which commits. No 40P01, and the copies equal their sources. The test commits R as soon
// as the trace shows the first attempt refused; the runner's next attempt starts only after its
// wait of up to 10 ms and runs the whole handler again before its commit, so R's commit comes first
// [INFERENCE: not yet run on the merged head].
func TestAMoveBetweenEqualRanksBesideAMarkedReparentCommitsThroughTheRunner(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "RUN")
	x, y := viewIssue(t, handler, "RUN", "Run neighbour", "alice"), viewIssue(t, handler, "RUN", "Run first", "alice")
	z, m := viewIssue(t, handler, "RUN", "Run second", "alice"), viewIssue(t, handler, "RUN", "Moved", "alice")
	seedExec(t, database, "equal ranks", `update issues set rank = 'M', created_at = '2026-01-01'::timestamptz + number * interval '1 second' where key = any($1)`, []string{x, y, z})
	r := beginMarkedReparentHolding(t, database, y)
	response, attempts := writeBesideMarkedReparent(t, handler, database, r, http.MethodPatch, "/api/v1/issues/"+m,
		map[string]any{"rank": map[string]string{"after": x, "before": y}})
	if response.Code != http.StatusOK {
		t.Fatalf("the move: %d %s, want 200 at a later attempt; attempts %+v", response.Code, response.Body.String(), attempts)
	}
	if len(attempts) < 2 || attempts[0].SQLState != "40001" || attempts[len(attempts)-1].Status != http.StatusOK {
		t.Fatalf("the runner's attempts are %+v, want the first refused with 40001 and a later one answered 200", attempts)
	}
	if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
		t.Fatalf("the copies of %v differ from their sources", differ)
	}
}

// TestAPriorityMoveBesideAMarkedReparentCommitsThroughTheRunner is the fourth cycle case: a
// priority move of an issue whose descendants inherit it appends an issue.updated on each, whose
// rows fire writer 5 at the commit, while a marked reparent's recompute R holds one descendant's
// row of issue_resolved. The plan expects the first attempt refused and a later attempt of the
// runner committed once R commits. [INFERENCE] The move's own issue_resolved_recompute runs first
// at its commit and upserts that descendant's row with no `nowait`, so it may wait for R rather than
// refuse, and then commit at its first attempt; the test accepts either, holds both to no 40P01 and
// to a move that commits, and logs which it saw, so the merged head shows which the plan's sentence
// describes.
func TestAPriorityMoveBesideAMarkedReparentCommitsThroughTheRunner(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "PMOV")
	create := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": "PMOV", "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
	}
	root := create("The moved root", "")
	create("A child", root)
	held := create("The held child", root)
	r := beginMarkedReparentHolding(t, database, held)
	response, attempts := writeBesideMarkedReparent(t, handler, database, r, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 1})
	if response.Code != http.StatusOK {
		t.Fatalf("the priority move: %d %s, want 200; attempts %+v", response.Code, response.Body.String(), attempts)
	}
	switch {
	case len(attempts) >= 2 && attempts[0].SQLState == "40001":
		t.Logf("the first attempt was refused with 40001 and attempt %d committed: %+v", len(attempts), attempts)
	case len(attempts) == 1:
		t.Logf("the move waited for R and committed at its first attempt: %+v", attempts)
	default:
		t.Fatalf("the runner's attempts are %+v, want the first refused with 40001 and a later one committed, or one that committed", attempts)
	}
	if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
		t.Fatalf("the copies of %v differ from their sources", differ)
	}
}
