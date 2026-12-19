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
// migration marked non-transactional only as one idempotent, non-unique CREATE INDEX
// CONCURRENTLY (concurrentIndex), and fails unless each column of removalIndexedColumns has a
// migration of its own, <version>_issue_tree_<table>_<column>_index.up.sql, marked
// non-transactional, whose one statement builds a plain index of the table on that column alone,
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
			t.Errorf("the migration %s, marked non-transactional %t, runs %q, want it marked non-transactional and its one statement a concurrent build of a plain index on %s, the one concurrent index build pgmigrate admits in a migration (concurrentIndex)",
				own[0].Name, own[0].NonTransactional, statements, want)
		}
	}
}

// Each foreign-key check of a document's removal probes an index, and the removal's transaction
// sets a lock_timeout.
//
// On a migrated database, every foreign key that references artifacts (id) is read from the
// catalogue (everyArtifactKey), the four of removalIndexedColumns among them. For each key the
// read its check makes when a row of artifacts is deleted is planned with no value for its uuid
// parameter (explaintest.GenericPlan) and sequential scans off: the plan holds an Index Scan, an
// Index Only Scan or a Bitmap Index Scan on an index whose first key column
// (explaintest.IndexKeys.FirstKey) is the key's column, and no Seq Scan. An index that serves the
// read through a later column, as user_document_reads_pkey (login, artifact_id) does, does not
// count. Each of the four columns' indexes is built concurrently by a migration of its own, the
// one statement pgmigrate admits in a migration that runs outside a transaction (concurrentIndex,
// requireRemovalIndexMigrations).
//
// Then a document made by typing a title (POST /api/v1/issues/{key}/artifacts) is removed
// (DELETE /api/v1/artifacts/{id}) while a second transaction holds user_document_reads in access
// exclusive mode. The removal sets its five-second lock_timeout, fails with PostgreSQL's
// lock_not_available (55P03), and rolls back while that lock remains held. Its HTTP refusal may
// arrive later on a loaded machine. The document's row stands, and the removal sent again after
// release answers 204 and the row is gone.
func TestEachForeignKeyCheckOfARemovalProbesAnIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	requireRemovalIndexMigrations(t)
	trace := &statementTrace{}
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, tracer: trace})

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
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds user_document_reads: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table user_document_reads in access exclusive mode`); err != nil {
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
		handler.ServeHTTP(response, request)
		answered <- answer{response: response, after: time.Since(sent)}
	}()
	refused := testwait.Receive(t, "the removal to answer at its lock_timeout while user_document_reads stands locked", answered)
	if refused.response.Code != http.StatusInternalServerError {
		t.Fatalf("the removal answered %d after %.1f s while user_document_reads stood locked, want 500 INTERNAL from its lock_timeout: %s",
			refused.response.Code, refused.after.Seconds(), refused.response.Body.String())
	}
	requireRemovalLockTimeoutRefusal(t, trace.recorded())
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

// requireRemovalLockTimeoutRefusal reads every statement of a traced pool
// (statementTrace.recorded) and fails unless exactly one of them ended with lock_not_available
// (55P03), the transaction of that statement set a five-second lock_timeout after its begin and
// before the failure, and its backend's first rollback after the failure succeeded. A removal
// that tries again after its refusal waits a lock_timeout of its own each time, so a second
// 55P03 fails here.
func requireRemovalLockTimeoutRefusal(t *testing.T, events []statementTraceEvent) {
	t.Helper()
	var refusals []int
	for at, event := range events {
		var failure *pgconn.PgError
		if event.ended && errors.As(event.err, &failure) && failure.Code == "55P03" {
			refusals = append(refusals, at)
		}
	}
	if len(refusals) == 0 {
		t.Fatalf("the test pool's statements ended with %v, want the removal's lock_not_available (55P03) at its lock_timeout", events)
	}
	if len(refusals) != 1 {
		t.Fatalf("%d of the test pool's statements ended with lock_not_available (55P03), want the removal's one refusal at its lock_timeout; statements: %v",
			len(refusals), events)
	}
	failed := refusals[0]
	pid := events[failed].pid
	bounded := false
	for at := failed - 1; at >= 0; at-- {
		event := events[at]
		if event.pid != pid {
			continue
		}
		if searchTransactionBegins(event.sql) {
			break
		}
		if event.ended && event.err == nil && strings.EqualFold(strings.TrimSpace(event.sql), "set local lock_timeout = '5s'") {
			bounded = true
		}
	}
	rolledBack := false
	for _, event := range events[failed+1:] {
		if event.pid == pid && event.ended && strings.EqualFold(strings.TrimSpace(event.sql), "rollback") {
			rolledBack = event.err == nil
			break
		}
	}
	if !bounded || !rolledBack {
		t.Fatalf("the removal's backend %d set its five-second lock_timeout in its transaction: %t, rolled it back: %t; statements: %v",
			pid, bounded, rolledBack, events)
	}
}
