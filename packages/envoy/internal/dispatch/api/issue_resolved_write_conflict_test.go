package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAProjectionWriteConflictKeepsItsPostgresCause(t *testing.T) {
	t.Parallel()
	pgErr := &pgconn.PgError{Code: "40001", Message: store.IssueResolvedCopyRefusal}
	for _, row := range []struct {
		name string
		err  error
	}{
		{"direct", pgErr},
		{"wrapped", fmt.Errorf("commit issue write: %w", pgErr)},
	} {
		t.Run(row.name, func(t *testing.T) {
			conflict := priorityMembersWriteConflict(row.err)
			var refusal *apiError
			if !errors.As(conflict, &refusal) || refusal.code != apicode.WriteConflict || refusal.retryAfter != 1 {
				t.Fatalf("mapped %v to %v; want WRITE_CONFLICT with Retry-After 1", row.err, conflict)
			}
			if errors.Unwrap(refusal) != row.err || !errors.Is(conflict, row.err) || !errors.Is(conflict, pgErr) {
				t.Fatalf("mapped error did not keep the original error %v as its cause", row.err)
			}
			var found *pgconn.PgError
			if !errors.As(conflict, &found) || found != pgErr {
				t.Fatalf("mapped error exposes PostgreSQL error %p, want original %p", found, pgErr)
			}
			for _, version := range []apiVersion{apiV1, apiV2} {
				response := httptest.NewRecorder()
				handler := withAPIVersion(version, func(w http.ResponseWriter, r *http.Request) {
					(&server{}).writeHandlerError(w, r, fmt.Errorf("handler context: %w", conflict))
				})
				handler(response, httptest.NewRequest(http.MethodPatch, "/api/scratch", nil))
				code, message := refusalOf(t, response)
				if response.Code != http.StatusServiceUnavailable || code != "WRITE_CONFLICT" ||
					response.Header().Get("Retry-After") != "1" || message != refusal.message {
					t.Fatalf("version %d: answered %d Retry-After %q %s", version, response.Code, response.Header().Get("Retry-After"), response.Body)
				}
			}
		})
	}
}

func TestOnlyTheProjectionTargetRowRefusalIsAWriteConflict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
	}{
		{"no error", nil},
		{"another serialization failure", &pgconn.PgError{Code: "40001", Message: "could not serialize access due to concurrent update"}},
		{"another SQLSTATE", &pgconn.PgError{Code: "55P03", Message: store.IssueResolvedCopyRefusal}},
		{"matching text without a PostgreSQL error", errors.New(store.IssueResolvedCopyRefusal)},
		{"an ordinary error", errors.New("commit failed")},
	} {
		t.Run(row.name, func(t *testing.T) {
			if conflict := priorityMembersWriteConflict(row.err); conflict != nil {
				t.Fatalf("mapped unrelated error %v to %v", row.err, conflict)
			}
		})
	}
}

func TestAProjectionWriteConflictLogsNoErrorText(t *testing.T) {
	// Not parallel: captureLogs swaps the default logger.
	logs := captureLogs(t)
	pgErr := &pgconn.PgError{Code: "40001", Message: store.IssueResolvedCopyRefusal}
	conflict := priorityMembersWriteConflict(fmt.Errorf("private commit context: %w", pgErr))
	mux := http.NewServeMux()
	const route = "PATCH /api/v2/issues/{key}"
	mux.HandleFunc(route, withAPIVersion(apiV2, func(w http.ResponseWriter, r *http.Request) {
		(&server{}).writeHandlerError(w, r, fmt.Errorf("private caller context: %w", conflict))
	}))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPatch, "/api/v2/issues/ALPHA-1", nil))
	logged := logs.String()
	for _, want := range []string{"level=WARN", "dispatch: projection write conflicted with a write in flight", "code=WRITE_CONFLICT", "sqlstate=40001", `route="` + route + `"`} {
		if !strings.Contains(logged, want) {
			t.Errorf("the warning lacks %q: %s", want, logged)
		}
	}
	for _, unwanted := range []string{store.IssueResolvedCopyRefusal, "private commit context", "private caller context", "level=ERROR"} {
		if strings.Contains(logged, unwanted) {
			t.Errorf("the warning holds %q: %s", unwanted, logged)
		}
	}
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("answered %d %s, want 503", response.Code, response.Body)
	}
}

// holdUnmarkedIssueResolvedRow holds only the projection row, as an unmarked event insert's
// deferred copy writer can at commit. It takes neither an issues row nor a projection advisory
// lock, so the API write can reach its later copy without waiting on an issues row.
func holdUnmarkedIssueResolvedRow(t *testing.T, database *store.Store, key string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var one int
	if err := tx.QueryRow(t.Context(), `select 1 from issue_resolved where issue_key = $1 for no key update`, key).Scan(&one); err != nil {
		t.Fatalf("hold %s's issue_resolved row: %v", key, err)
	}
	return tx
}

// seedPriorityStatusCopyIssues leaves the parent outside the child's recompute subtree. The
// child's status write appends child.status on that parent, whose last_event_id copy is later
// than the child's first copy, even though the recompute already holds each descendant's row.
func seedPriorityStatusCopyIssues(t *testing.T, handler http.Handler, project string) (parent, child, grandchild string) {
	t.Helper()
	parent = createdIssue(t, "parent in progress", createIssueUnder(t, handler, project, "Parent in progress", "", nil)).Key
	succeeded(t, "set parent in progress", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"status": "in_progress"}, "alice"))
	child = createdIssue(t, "child to change", createIssueUnder(t, handler, project, "Child to change", parent, nil)).Key
	succeeded(t, "set child todo", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, "alice"))
	grandchild = createdIssue(t, "inheriting grandchild", createIssueUnder(t, handler, project, "Inheriting grandchild", child, map[string]any{"priority": nil})).Key
	succeeded(t, "set grandchild todo", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild, map[string]any{"status": "todo"}, "alice"))
	return parent, child, grandchild
}

func requireProjectionCopyRefusal(t *testing.T, response *httptest.ResponseRecorder, skipMapping bool) {
	t.Helper()
	wantStatus, wantCode := http.StatusServiceUnavailable, "WRITE_CONFLICT"
	wantRetry := "1"
	if skipMapping {
		wantStatus, wantCode, wantRetry = http.StatusInternalServerError, "INTERNAL", ""
	}
	code, _ := refusalOf(t, response)
	if response.Code != wantStatus || code != wantCode || response.Header().Get("Retry-After") != wantRetry {
		t.Fatalf("skip mapping %t: answered %d Retry-After %q %s, want %d %s Retry-After %q", skipMapping, response.Code, response.Header().Get("Retry-After"), response.Body, wantStatus, wantCode, wantRetry)
	}
}

func TestACopyWriteMeetingAHeldIssueResolvedRowAnswersWriteConflict(t *testing.T) {
	t.Parallel()
	for _, skipMapping := range []bool{false, true} {
		t.Run(fmt.Sprintf("skip mapping %t", skipMapping), func(t *testing.T) {
			t.Run("move between equal ranks", func(t *testing.T) {
				handler, database, _ := newTestServer(t, testServerOptions{skipWriteConflictMapping: skipMapping, documentClock: clocktest.Held()})
				seedPeople(t, database, "alice")
				createTestProject(t, handler, "HOLD")
				x := viewIssue(t, handler, "HOLD", "Run neighbour", "alice")
				y := viewIssue(t, handler, "HOLD", "Run first", "alice")
				z := viewIssue(t, handler, "HOLD", "Run second", "alice")
				m := viewIssue(t, handler, "HOLD", "Moved into the run", "alice")
				seedExec(t, database, "equal ranks with distinct creation times", `update issues set rank = 'M', created_at = '2026-01-01'::timestamptz + number * interval '1 second' where key = any($1)`, []string{x, y, z})
				var before string
				if err := database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, m).Scan(&before); err != nil {
					t.Fatal(err)
				}
				held := holdUnmarkedIssueResolvedRow(t, database, y)
				path := "/api/v2/issues/" + m
				body := map[string]any{"rank": map[string]string{"after": x, "before": y}}
				requireProjectionCopyRefusal(t, dispatchRequest(t, handler, http.MethodPatch, path, body, "alice"), skipMapping)
				var after string
				if err := database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, m).Scan(&after); err != nil || after != before {
					t.Fatalf("refused move left rank %q (%v), want %q", after, err, before)
				}
				if err := held.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if response := dispatchRequest(t, handler, http.MethodPatch, path, body, "alice"); response.Code != http.StatusOK {
					t.Fatalf("move after release: %d %s, want 200", response.Code, response.Body)
				}
				if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
					t.Fatalf("the copies of %v differ from their sources", differ)
				}
			})
			t.Run("priority and status with a parent outside the subtree", func(t *testing.T) {
				handler, database, _ := newTestServer(t, testServerOptions{skipWriteConflictMapping: skipMapping, documentClock: clocktest.Held()})
				seedPeople(t, database, "alice")
				createTestProject(t, handler, "PSTAT")
				parent, child, grandchild := seedPriorityStatusCopyIssues(t, handler, "PSTAT")
				held := holdUnmarkedIssueResolvedRow(t, database, parent)
				path := "/api/v2/issues/" + child
				body := map[string]any{"priority": 2, "status": "in_progress"}
				requireProjectionCopyRefusal(t, dispatchRequest(t, handler, http.MethodPatch, path, body, "alice"), skipMapping)
				var priority *int
				var status string
				if err := database.Pool.QueryRow(t.Context(), `select priority, status from issues where key = $1`, child).Scan(&priority, &status); err != nil || priority != nil || status != "todo" {
					t.Fatalf("refused PATCH left priority %v, status %q (%v), want no priority and todo", priority, status, err)
				}
				if err := held.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if response := dispatchRequest(t, handler, http.MethodPatch, path, body, "alice"); response.Code != http.StatusOK {
					t.Fatalf("priority and status after release: %d %s, want 200", response.Code, response.Body)
				}
				if err := database.Pool.QueryRow(t.Context(), `select priority, status from issues where key = $1`, child).Scan(&priority, &status); err != nil || priority == nil || *priority != 2 || status != "in_progress" {
					t.Fatalf("committed PATCH left priority %v, status %q (%v), want 2 and in_progress", priority, status, err)
				}
				if err := database.Pool.QueryRow(t.Context(), `select priority from issue_resolved where issue_key = $1`, grandchild).Scan(&priority); err != nil || priority == nil || *priority != 2 {
					t.Fatalf("grandchild resolves priority %v (%v), want 2", priority, err)
				}
				if differ := storedSortValuesThatDiffer(t, database); len(differ) > 0 {
					t.Fatalf("the copies of %v differ from their sources", differ)
				}
			})
		})
	}
}
