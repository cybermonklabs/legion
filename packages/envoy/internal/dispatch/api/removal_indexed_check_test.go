package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// removalIndexedColumns are the four columns whose foreign key to artifacts (id) an index of its
// own leads, where no other index of the table leads with the column over every row:
// asks.block_artifact_id, whose asks_block_id_unique holds only the rows where block_id is not
// null; related_checks.source_artifact_id; user_document_reads.artifact_id, whose primary key
// leads with login; and write_suggestions.source_artifact_id, whose
// write_suggestions_pending_artifact holds only the rows where outcome = 'ignored'. Without that
// index the check of each key, which a delete of a row of artifacts runs, reads its whole table.
var removalIndexedColumns = []artifactColumn{
	{table: "asks", column: "block_artifact_id"},
	{table: "related_checks", column: "source_artifact_id"},
	{table: "user_document_reads", column: "artifact_id"},
	{table: "write_suggestions", column: "source_artifact_id"},
}

// artifactColumn is one column of the catalogue that can name an artifact: the table holding it
// and its own name, read from the catalogue rather than named by hand, so a key a later change
// adds is read too.
type artifactColumn struct {
	table, column string
}

func (c artifactColumn) String() string { return c.table + "." + c.column }

// catalogueColumns runs one catalogue reading: list is the statement naming each table and
// column, count the statement counting what list must have reached. A reading that reached only
// part of them fails here rather than passing as emptiness later.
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

// everyArtifactKey is every foreign key of the catalogue that points at artifacts(id), by the
// table and the column holding it. A key over more than one column is left out of the listing and
// counted all the same, so a composite key a later change adds fails the count rather than being
// read as its first column.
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

// removalIndexedPlan is the generic plan (explaintest.GenericPlan) of the read the check of the
// foreign key on key makes when a row of artifacts is deleted, the rows of key's table whose
// column names that row, by a uuid the plan is built without: a key that takes no action probes
// those rows, one that cascades deletes them and one that sets null updates them, each through
// the scan this read plans. Sequential scans are off: the test's tables are small, and on a small
// table the planner reads the whole table though an index is there.
func removalIndexedPlan(t *testing.T, ctx context.Context, connection *pgxpool.Conn, key artifactColumn) []explaintest.Node {
	t.Helper()
	plan := explaintest.GenericPlan(t, ctx, connection, "removal_check",
		"select 1 from only "+key.table+" where "+key.column+" = $1",
		[]string{"uuid"}, []string{"'00000000-0000-0000-0000-000000000000'"},
		"set local enable_seqscan = off")
	return explaintest.Nodes(t, plan)
}

// removalIndexedKeyName is the name of the foreign key to artifacts (id) on key, which a failure
// names.
func removalIndexedKeyName(t *testing.T, ctx context.Context, database *store.Store, key artifactColumn) string {
	t.Helper()
	var name string
	if err := database.Pool.QueryRow(ctx, `
		select k.conname::text
		from pg_constraint k join pg_attribute a on a.attrelid = k.conrelid and a.attnum = k.conkey[1]
		where k.contype = 'f' and k.confrelid = 'artifacts'::regclass
		  and k.conrelid = $1::regclass and a.attname = $2
	`, key.table, key.column).Scan(&name); err != nil {
		t.Fatalf("read the name of the foreign key on %s: %v", key, err)
	}
	return name
}

// requireRemovalIndexMigrations reads the migration set through pgmigrate.Load, which admits a
// migration marked non-transactional only as one idempotent CREATE [UNIQUE] INDEX CONCURRENTLY or
// DROP INDEX CONCURRENTLY (concurrentIndex), and fails unless each column of
// removalIndexedColumns has a migration of its own,
// <version>_issue_tree_<table>_<column>_index.up.sql, marked non-transactional, whose one
// statement builds a plain index of the table on that column alone,
// concurrently: no partial index, no expression and no second column. A build of the same index
// inside a transaction, or the four builds in one file, leaves the plans below as they are and
// fails here.
func requireRemovalIndexMigrations(t *testing.T) {
	t.Helper()
	migrations, err := pgmigrate.Load(os.DirFS("../store"), "migrations")
	if err != nil {
		t.Fatalf("load the store's migrations: %v", err)
	}
	for _, want := range removalIndexedColumns {
		suffix := "_issue_tree_" + want.table + "_" + want.column + "_index.up.sql"
		var own []pgmigrate.Migration
		for _, migration := range migrations {
			if strings.HasSuffix(migration.Name, suffix) {
				own = append(own, migration)
			}
		}
		if len(own) != 1 {
			t.Errorf("%d migrations are named <version>%s, want one of its own building the index on %s", len(own), suffix, want)
			continue
		}
		build := regexp.MustCompile(`(?i)^create index concurrently if not exists \S+ on (only )?(public\.)?` +
			regexp.QuoteMeta(want.table) + ` ?\( ?` + regexp.QuoteMeta(want.column) + ` ?\)$`)
		statements := pgmigrate.Statements(own[0].SQL)
		normalized := make([]string, len(statements))
		for index, statement := range statements {
			normalized[index] = strings.Join(strings.Fields(statement), " ")
		}
		if !own[0].NonTransactional || len(normalized) != 1 || !build.MatchString(normalized[0]) {
			t.Errorf("the migration %s, marked non-transactional %t, runs %q, want it marked non-transactional and its one statement a concurrent build of a plain index on %s, as pgmigrate admits in a migration that runs outside a transaction (concurrentIndex)",
				own[0].Name, own[0].NonTransactional, statements, want)
		}
	}
}

// Each foreign-key check of a document's removal probes an index, and the removal stops if a
// lock stays held past the transaction bound.
//
// On a migrated database, every foreign key that references artifacts (id) is read from the
// catalogue (everyArtifactKey), the four of removalIndexedColumns among them. For each key the
// read its check makes when a row of artifacts is deleted is planned with no value for its uuid
// parameter (explaintest.GenericPlan) and sequential scans off: the plan holds an Index Scan, an
// Index Only Scan or a Bitmap Index Scan on an index whose first key column
// (explaintest.IndexKeys.FirstKey) is the key's column, and no Seq Scan. An index that serves the
// read through a later column, as user_document_reads_pkey (login, artifact_id) does, does not
// count. Each of the four columns' indexes is built concurrently by a migration of its own that
// runs outside a transaction (concurrentIndex, requireRemovalIndexMigrations).
//
// Then a document made by typing a title is removed while a second transaction holds a SHARE lock
// on user_document_reads. This lets the removal's own reads through and blocks the cascade of its
// DELETE FROM artifacts before the cascade can read rows. The test sees that exact removal queue
// behind the holder. It answers 503 TRANSACTION_TIMEOUT while the lock stands, and rolls back;
// the document's row stands. Once the lock is released, the removal sent again answers 204 and
// the row is gone.
func TestEachForeignKeyCheckOfARemovalProbesAnIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	requireRemovalIndexMigrations(t)
	trace := &statementTrace{}
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, tracer: trace})

	keys := everyArtifactKey(t, database)
	t.Logf("%d foreign keys reference artifacts (id)", len(keys))
	for _, want := range removalIndexedColumns {
		if !slices.Contains(keys, want) {
			t.Errorf("no foreign key on %s", want)
		}
	}
	// The plans run on one connection, let go before the removal below takes its own.
	func() {
		connection, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection for the plans: %v", err)
		}
		defer connection.Release()
		firstKeys := explaintest.NewIndexKeys(database.Pool)
		scans := []string{"Index Scan", "Index Only Scan", "Bitmap Index Scan"}
		for _, key := range keys {
			nodes := removalIndexedPlan(t, ctx, connection, key)
			sequential, led := false, false
			for _, node := range nodes {
				switch {
				case node.Type == "Seq Scan":
					sequential = true
				case slices.Contains(scans, node.Type) && firstKeys.FirstKey(t, node.Index) == key.column:
					led = true
				}
			}
			if sequential || !led {
				t.Errorf("the foreign key %s of %s plans no scan of an index led by %s", removalIndexedKeyName(t, ctx, database, key), key, key.column)
				t.Logf("the generic plan of the check of %s: %v", key, nodes)
			}
		}
	}()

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

// documentRowStands reads whether the document's row of artifacts stands.
func documentRowStands(t *testing.T, ctx context.Context, database *store.Store, artifactID string) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from artifacts where id = $1)`, artifactID).Scan(&stands); err != nil {
		t.Fatalf("read whether the document's row stands: %v", err)
	}
	return stands
}

// requireRemovalLockTimeoutRefusal checks that the queued statement was the artifact DELETE, not
// a preflight read. Its transaction must have set the bound before attempting the DELETE. Either
// Postgres or the request's own deadline can end the wait.
func requireRemovalLockTimeoutRefusal(t *testing.T, events []statementTraceEvent, pid uint32) {
	t.Helper()
	const bound = `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`
	const deleteArtifact = `delete from artifacts where id = $1`
	bounded, refusals := false, 0
	for _, event := range events {
		if event.pid != pid || !event.ended {
			continue
		}
		switch {
		case searchTransactionBegins(event.sql):
			bounded = false
		case event.sql == bound:
			bounded = event.err == nil
		case event.sql == deleteArtifact:
			var failure *pgconn.PgError
			if !bounded || !(errors.Is(event.err, context.DeadlineExceeded) ||
				errors.As(event.err, &failure) && (failure.Code == "25P04" || failure.Code == "57014" || failure.Code == "55P03")) {
				t.Fatalf("the removal's DELETE did not stop at the transaction bound (bound set: %t): %v", bounded, event.err)
			}
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("the removal's backend %d ran %d artifact DELETEs that stopped at the bound, want 1; statements: %v", pid, refusals, events)
	}
}
