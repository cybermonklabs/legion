package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// removeDocument sends DELETE /api/v1/artifacts/{id} as alice, the person who made the document.
func removeDocument(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+artifactID, nil, "alice")
}

// removedDocument removes a document that must go, and fails the test when it does not.
func removedDocument(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	response := removeDocument(t, handler, artifactID)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("remove document %s: status=%d body=%s, want 204 and no body", artifactID, response.Code, response.Body.String())
	}
}

// emptyDocument makes one of the issue's documents by typing a title: the JSON create with no
// content, which is the only way a document this route removes comes about.
func emptyDocument(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts",
		map[string]any{"name": name}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("make %q with no content: status=%d body=%s", name, response.Code, response.Body.String())
	}
	made := decodeBody[uploadedArtifact](t, response)
	if made.Artifact.Kind != "doc" || len(made.Artifact.Versions) != 1 {
		t.Fatalf("%q made = %#v, want one empty document of kind doc", name, made.Artifact)
	}
	return made.Artifact
}

// artifactColumn is one column of the catalogue that can name an artifact: the table holding it
// and its own name. The census below reads them rather than naming a table by hand, so a table a
// later change adds fails this test rather than leaking rows.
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
		t.Fatalf("the census read %d of %s and the catalogue holds %d; the reading must reach every one of them",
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

// everyArtifactIDColumn is every uuid column of the catalogue whose name ends in artifact_id.
// Several of those carry no foreign key on purpose, so that a migration that adds the column
// takes no lock on the large table a key would point at, and they are the reason this reading
// stands beside the keys.
func everyArtifactIDColumn(t *testing.T, database *store.Store) []artifactColumn {
	t.Helper()
	const where = `
		from information_schema.columns c
		join information_schema.tables t
		  on t.table_schema = c.table_schema and t.table_name = c.table_name and t.table_type = 'BASE TABLE'
		where c.table_schema = 'public' and c.column_name like '%artifact\_id' and c.data_type = 'uuid'
	`
	return catalogueColumns(t, database, "the uuid columns named artifact_id",
		`select c.table_name, c.column_name `+where+` order by 1, 2`,
		`select count(*)::int `+where)
}

// censusExempt are the uuid columns named artifact_id whose value is no record of the document it
// names, so the census reads past them. document_search_backfill.artifact_id is the search fill's
// keyset cursor (migration 20261101182501): a position in the fill, the highest document id the
// pass has covered, and not a record of that document. A removal leaves it where it is, because
// the boot's fill reads that one row every time and the keyset goes on from an id whether or not
// a document still has it (dispatch://INFRA-4018).
//
// The three revision tables of the question map hold the document's key as it stood:
// question_document_revisions and question_version_revisions each carry the document, and
// question_owner_revisions carries the document that owns the asks and comments of no issue. They
// carry no foreign key and no row is deleted but by a fold, so a key's revision never falls and a
// key taken again keeps rising from where it stood. The removal itself moves the document and its
// versions' stamps, so each leaves a row for it by design, which no reader reads as a record of
// the document.
var censusExempt = []artifactColumn{
	{table: "document_search_backfill", column: "artifact_id"},
	{table: "question_document_revisions", column: "artifact_id"},
	{table: "question_owner_revisions", column: "artifact_id"},
	{table: "question_version_revisions", column: "artifact_id"},
}

// assertNoRowNamesTheDocument is the census: no row of the catalogue names the removed document.
// It reads the catalogue twice - every foreign key to artifacts(id), and every uuid column whose
// name ends in artifact_id but those censusExempt names - and then refs, where a row written from
// the document holds its uuid in from_id under no key at all. An exempt column the catalogue no
// longer holds fails the census, so the exemption cannot outlive the column it is for.
func assertNoRowNamesTheDocument(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	keys := everyArtifactKey(t, database)
	columns := everyArtifactIDColumn(t, database)
	if len(keys) == 0 || len(columns) < len(keys) {
		t.Fatalf("the census read %d foreign keys and %d uuid artifact_id columns; every key's column is one of those columns",
			len(keys), len(columns))
	}
	for _, exempt := range censusExempt {
		if !slices.Contains(columns, exempt) {
			t.Fatalf("the census exempts %s, which is not one of the uuid artifact_id columns it read: %v", exempt, columns)
		}
	}
	for _, column := range slices.Concat(keys, columns) {
		if slices.Contains(censusExempt, column) {
			continue
		}
		var held bool
		if err := database.Pool.QueryRow(ctx,
			`select exists(select 1 from `+column.table+` where `+column.column+` = $1)`, artifactID).Scan(&held); err != nil {
			t.Fatalf("read %s for the removed document: %v", column, err)
		}
		if held {
			t.Fatalf("%s still holds a row for the removed document %s", column, artifactID)
		}
	}
	var cited bool
	if err := database.Pool.QueryRow(ctx,
		`select exists(select 1 from refs where from_id = $1)`, artifactID).Scan(&cited); err != nil {
		t.Fatalf("read refs for the removed document: %v", err)
	}
	if cited {
		t.Fatalf("refs still holds a row for the removed document %s", artifactID)
	}
}

// Removing the document the search fill's cursor names leaves the fill's progress row as it was,
// and the boot's fill still runs after it (dispatch://INFRA-4018). document_search_backfill holds
// one row (migration 20261101182501), whose artifact_id is the keyset cursor: the highest document
// id the pass has covered, and no row of that document's. A removal that deleted it where the
// cursor equals the removed id left the table empty, and store.FillDocumentSearch, which the boot
// runs before the server serves (cmd/dispatch/startup_database.go), then failed its read of the row, so no
// process could start again.
//
// The cursor is set rather than reached by a pass, since which document a pass ends on is the
// order of random ids: a finished pass names its last document, and a running one the last
// document of the batch it committed. Both states are cases here, each on a database of its own.
// Each reads the row, runs the census while the cursor still holds the removed id, and then runs
// the fill; the row and the fill report with Errorf, so a failure of the first still reports the
// last. The census is the removal's own (assertNoRowNamesTheDocument), and it holds every other
// row to naming the document no more: only the cursor, which censusExempt says is a position in
// the fill, may keep the removed id.
func TestRemovingTheDocumentTheSearchFillCursorNamesKeepsTheFillsProgressRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, pass := range []struct {
		state string
		done  bool
	}{{"finished", true}, {"running", false}} {
		t.Run("a "+pass.state+" pass", func(t *testing.T) {
			// Each pass builds a server and a database of its own, so the two run beside each other.
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "TEST", "A document the search fill reached last", "# Spec\n\nA passage.\n")
			document := emptyDocument(t, handler, issue.Key, "Cursor notes")
			set, err := database.Pool.Exec(ctx,
				`update document_search_backfill set artifact_id = $1, done = $2`, document.ID, pass.done)
			if err != nil || set.RowsAffected() != 1 {
				t.Fatalf("set the fill's cursor to %s: %d rows, %v; want its one row", document.ID, set.RowsAffected(), err)
			}

			removedDocument(t, handler, document.ID)

			var rows int
			var cursor string
			var done bool
			if err := database.Pool.QueryRow(ctx,
				`select count(*) over (), artifact_id::text, done from document_search_backfill`).Scan(&rows, &cursor, &done); err != nil {
				t.Errorf("read the fill's progress row after the removal of %s: %v", document.ID, err)
			} else if rows != 1 || cursor != document.ID || done != pass.done {
				t.Errorf("the fill's progress is %d rows, cursor %s, done %v after the removal, want its one row as it was: cursor %s, done %v",
					rows, cursor, done, document.ID, pass.done)
			}
			assertNoRowNamesTheDocument(t, database, document.ID)
			if _, err := database.FillDocumentSearch(ctx, versions.HeadForm); err != nil {
				t.Errorf("the boot's fill after the removal of the document its cursor names: %v", err)
			}
		})
	}
}
