package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

// A document made by typing a title (POST /api/v1/issues/{key}/artifacts) is removed
// (DELETE /api/v1/artifacts/{id}) while a second transaction holds user_document_reads in access
// exclusive mode. The removal fails at its lock_timeout and rolls back while that lock remains
// held. Its HTTP refusal may arrive later on a loaded machine. The document's row stands, and the
// removal sent again after release answers 204 and the row is gone.
func TestEachForeignKeyCheckOfARemovalProbesAnIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})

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
