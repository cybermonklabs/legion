package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type artifactColumn struct {
	table, column string
}

func (c artifactColumn) String() string { return c.table + "." + c.column }

func catalogueColumns(t *testing.T, database *store.Store, what, list, count string) []artifactColumn {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, list)
	if err != nil {
		t.Fatalf("list %s: %v", what, err)
	}
	defer rows.Close()
	read := []artifactColumn{}
	for rows.Next() {
		var column artifactColumn
		if err := rows.Scan(&column.table, &column.column); err != nil {
			t.Fatalf("scan one of %s: %v", what, err)
		}
		read = append(read, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list %s: %v", what, err)
	}
	var held int
	if err := database.Pool.QueryRow(ctx, count).Scan(&held); err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	if len(read) != held {
		t.Fatalf("the reading found %d of %s and the catalogue holds %d; the reading must reach every one of them",
			len(read), what, held)
	}
	return read
}

func everyArtifactKey(t *testing.T, database *store.Store) []artifactColumn {
	t.Helper()
	return catalogueColumns(t, database, "the foreign keys to artifacts(id)", `
		select k.conrelid::regclass::text,
		       (select a.attname from pg_attribute a where a.attrelid = k.conrelid and a.attnum = k.conkey[1])
		from pg_constraint k
		where k.contype = 'f' and k.confrelid = 'artifacts'::regclass and array_length(k.conkey, 1) = 1
		order by 1, 2
	`, `
		select count(*)::int from pg_constraint
		where contype = 'f' and confrelid = 'artifacts'::regclass
	`)
}

func TestARemovalBlockedByTheReadTableEndsAtItsTransactionBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
<<<<<<< 05a4f6ee
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
=======
	trace := &statementTrace{}
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, tracer: trace})
>>>>>>> origin/legion/i19-e812

	createTestProject(t, handler, "TEST")
	issue := titleIssue(t, handler, "A document removed behind a held lock")
	document := emptyDocument(t, handler, issue.Key, "Removal notes")
	remove, pid := oneConnectionHandler(t, deps)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds user_document_reads: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table user_document_reads in share mode`); err != nil {
		t.Fatalf("lock user_document_reads: %v", err)
	}
	type answer struct {
		response *httptest.ResponseRecorder
		after    time.Duration
	}
	answered := make(chan answer, 1)
	sent := time.Now()
	go func() {
		request := httptest.NewRequest(http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		remove.ServeHTTP(response, request)
		answered <- answer{response: response, after: time.Since(sent)}
	}()
	if early, answeredBeforeWait := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredBeforeWait {
		t.Fatalf("the removal answered %d before it queued behind the holder: %s", early.response.Code, early.response.Body.String())
	}
	refused := testwait.Receive(t, "the removal to answer at its transaction bound while user_document_reads stands locked", answered)
	code, _ := refusalOf(t, refused.response)
	if refused.response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("the removal answered %d after %.1f s while user_document_reads stood locked, want 503 TRANSACTION_TIMEOUT: %s",
			refused.response.Code, refused.after.Seconds(), refused.response.Body.String())
	}
<<<<<<< 05a4f6ee
	testwait.Until(t, "the timed-out removal to release its write lock on artifacts", func() (bool, bool) {
		var holdsWriteLock bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks
				where pid = $1 and locktype = 'relation' and relation = 'artifacts'::regclass
				  and mode = 'RowExclusiveLock' and granted)
		`, pid).Scan(&holdsWriteLock); err != nil {
			t.Fatalf("read the timed-out removal's write lock: %v", err)
		}
		return holdsWriteLock, !holdsWriteLock
	})
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	requireRemovalLockTimeoutRefusal(t, trace.recorded(), pid)
	testwait.Until(t, "the timed-out removal to release its write lock on artifacts", func() (bool, bool) {
		var holdsWriteLock bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks
				where pid = $1 and locktype = 'relation' and relation = 'artifacts'::regclass
				  and mode = 'RowExclusiveLock' and granted)
		`, pid).Scan(&holdsWriteLock); err != nil {
			t.Fatalf("read the timed-out removal's write lock: %v", err)
		}
		return holdsWriteLock, !holdsWriteLock
	})
>>>>>>> origin/legion/i19-e812
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the transaction that holds user_document_reads: %v", err)
	}
	t.Logf("the removal behind the held lock answered %d after %.1f s: %s", refused.response.Code, refused.after.Seconds(), refused.response.Body.String())
	if !documentRowStands(t, ctx, database, document.ID) {
		t.Errorf("the removal refused with %d left the document's row gone, want it standing", refused.response.Code)
	}
	removedDocument(t, handler, document.ID)
	if documentRowStands(t, ctx, database, document.ID) {
		t.Errorf("the removal sent again answered 204 and left the document's row standing, want it gone")
	}
}

func documentRowStands(t *testing.T, ctx context.Context, database *store.Store, artifactID string) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from artifacts where id = $1)`, artifactID).Scan(&stands); err != nil {
		t.Fatalf("read whether the document's row stands: %v", err)
	}
	return stands
}

func requireRemovalLockTimeoutRefusal(t *testing.T, events []statementTraceEvent, pid uint32) {
	t.Helper()
	const bound = `set_config('transaction_timeout', $1::text, true)`
	const deleteArtifact = `delete from artifacts where id = $1`
	bounded, refusals := false, 0
	for _, event := range events {
		if event.pid != pid || !event.ended {
			continue
		}
		switch {
		case removalTransactionBegins(event.sql):
			bounded = false
		case strings.Contains(event.sql, bound):
			bounded = event.err == nil
		case event.sql == deleteArtifact:
			state := store.ReadSQLState(event.err)
			if !bounded || !(errors.Is(event.err, context.DeadlineExceeded) ||
				state.Is("25P04") || state.Is(pgerrcode.QueryCanceled) || state.Is(pgerrcode.LockNotAvailable)) {
				t.Fatalf("the removal's DELETE did not stop at the transaction bound (bound set: %t): %v", bounded, event.err)
			}
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("the removal's backend %d ran %d artifact DELETEs that stopped at the bound, want 1; statements: %v", pid, refusals, events)
	}
}

func removalTransactionBegins(sql string) bool {
	normalized := strings.ToLower(strings.TrimSpace(sql))
	return normalized == "begin" || strings.HasPrefix(normalized, "begin ") || strings.HasPrefix(normalized, "start transaction")
}
