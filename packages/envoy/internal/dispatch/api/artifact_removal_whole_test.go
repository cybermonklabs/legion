package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func settleDocumentVersion(database *store.Store, documents docs.API, artifactID string, actor model.Actor) (docs.VersionResult, error) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return docs.VersionResult{}, err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	version, err := documents.SnapshotVersion(joined, artifactID, actor)
	if err != nil {
		return version, err
	}
	return version, ledger.Commit(ctx)
}

func removalAt(t *testing.T, handler http.Handler, version, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+artifactID, nil, "alice")
}

func assertRemovalRefused(t *testing.T, handler http.Handler, database *store.Store, what string, document model.Artifact, status int, code, sentence string) {
	t.Helper()
	before, err := json.Marshal(readDocument(t, handler, document.ID))
	if err != nil {
		t.Fatalf("encode %s before its refusal: %v", what, err)
	}
	for _, version := range []string{"v1", "v2"} {
		response := removalAt(t, handler, version, document.ID)
		gotCode, gotText := refusalOf(t, response)
		if response.Code != status || gotCode != code || gotText != sentence {
			t.Fatalf("remove %s at /api/%s: status=%d body=%s, want %d %s %q", what, version, response.Code, response.Body.String(), status, code, sentence)
		}
	}
	after, err := json.Marshal(readDocument(t, handler, document.ID))
	if err != nil {
		t.Fatalf("encode %s after its refusal: %v", what, err)
	}
	if string(after) != string(before) {
		t.Fatalf("%s after the refusal is\n%s\nand before it was\n%s", what, after, before)
	}
	requireNoDeletionRow(t, database, document.ID)
}

func requireNoDeletionRow(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifact_deletions where artifact_id = $1::uuid)`, artifactID).Scan(&held); err != nil {
		t.Fatalf("read the deletion row of %s: %v", artifactID, err)
	}
	if held {
		t.Fatalf("artifact_deletions holds a row for %s, want none: no route writes a delete mark", artifactID)
	}
}

func notUntouchedSentence(document model.Artifact, reason string) string {
	return fmt.Sprintf("artifact %s (%s) is not untouched: %s; a document is removed only while it holds nothing",
		document.Slug, document.Name, reason)
}

func assertCitedFromAnAskPartAlone(t *testing.T, database *store.Store, document model.Artifact) {
	t.Helper()
	var parts, others int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from ask_block_refs where to_kind = 'artifact' and to_id = $1),
		       (select count(*)::int from refs where to_kind = 'artifact' and to_id = $1)
		     + (select count(*)::int from block_refs where to_kind = 'artifact' and to_id = $1)
	`, document.RefKey).Scan(&parts, &others); err != nil {
		t.Fatalf("read what cites %s: %v", document.Slug, err)
	}
	if parts != 1 || others != 0 {
		t.Fatalf("%s is cited by %d ask parts and %d rows of refs and block_refs, want one ask part and nothing else",
			document.Slug, parts, others)
	}
}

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

var censusExempt = []artifactColumn{
	{table: "document_search_backfill", column: "artifact_id"},
	{table: "question_document_revisions", column: "artifact_id"},
	{table: "question_owner_revisions", column: "artifact_id"},
	{table: "question_version_revisions", column: "artifact_id"},
}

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
	for _, queue := range []string{
		"refs_grammar_owed", "refs_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed",
		"refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
	} {
		var owed bool
		if err := database.Pool.QueryRow(ctx,
			`select exists(select 1 from `+queue+` where id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
			t.Fatalf("read %s for the removed document: %v", queue, err)
		}
		if owed {
			t.Fatalf("%s still holds a row for the removed document %s", queue, artifactID)
		}
	}
	var embedded string
	if err := database.Pool.QueryRow(ctx, `
		select concat_ws(',',
			(select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
			(select count(*) from embeddings where kind = 'document' and id = $1),
			(select count(*) from embedding_window_states where kind = 'document_block' and owner_key = $1),
			(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1))
	`, artifactID).Scan(&embedded); err != nil {
		t.Fatalf("read the embedding rows of the removed document: %v", err)
	}
	if embedded != "0,0,0,0" {
		t.Fatalf("the removed document %s still holds windows, a whole-text embedding, a window state and meaning copies %s, want none", artifactID, embedded)
	}
}

type removedEvent struct {
	Artifact model.Artifact `json:"artifact"`
}

// The removal's delete of the artifact row takes a retirement row with it, as it takes the other
// cascading rows.
func TestAnUntouchedRetiredDocumentIsRemovedWhole(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "An untouched retired document", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Draft notes")
	retireTestDocument(t, database, document.ID)

	removedDocument(t, handler, document.ID)

	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifacts where id = $1)`, document.ID).Scan(&held); err != nil || held {
		t.Fatalf("the removed artifact row exists: %t (%v), want false", held, err)
	}
	assertNoRowNamesTheDocument(t, database, document.ID)
}

// An issue's decisions.md that plays no role, made by typing its title and never written in, is
// removed as any untouched document is, as the release before the delete mark removed it: the
// decisions step owes such a document its conversion, and the removal leaves it nothing to
// convert.
func TestUntouchedRoleLessDecisionsDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "An untouched decisions document", "# Spec\n")
	made := emptyDocument(t, handler, issue.Key, "Scratch notes")
	seedExec(t, database, "the role-less decisions.md an earlier build made", `
		update artifacts set slug = 'decisions-md', name = 'decisions.md' where id = $1::uuid
	`, made.ID)
	document := readDocument(t, handler, made.ID)
	if document.Slug != "decisions-md" || document.Role != "" {
		t.Fatalf("the document made as decisions.md is %s with role %q, want the role-less slug decisions-md", document.Slug, document.Role)
	}

	removedDocument(t, handler, document.ID)

	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from artifacts where id = $1)`, document.ID).Scan(&held); err != nil || held {
		t.Fatalf("the removed artifact row exists: %t (%v), want false", held, err)
	}
	assertNoRowNamesTheDocument(t, database, document.ID)
}

// The name a removed document held takes a new upload, which makes a document of its own: the
// removal leaves no row under that name for the upload to be refused by.
func TestRemovedNameTakesANewUpload(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "A name taken again", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Notes")
	removedDocument(t, handler, document.ID)

	again := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Notes", "# Notes\n\nWritten this time.\n").Artifact
	if again.ID == document.ID || again.Slug != document.Slug {
		t.Fatalf("the upload under the removed document's name made %s at %s, want a new document at %s", again.ID, again.Slug, document.Slug)
	}
}

// A document a database holds marked deleted - which no route of this build writes, and which a
// database a build that wrote the mark served can hold - is answered 204 by either delete route,
// and nothing changes: the mark and its count stand, and the row stays.
func TestDeleteOfAMarkedDocumentChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "A document a mark names", "# Spec\n")
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Marked notes", "# Marked\n\nWritten in.\n").Artifact
	seedExec(t, database, "a delete mark an earlier build wrote", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, '2026-12-10T00:00:00Z', '{"kind":"user","id":"bob"}', 1)
	`, document.ID)
	events := func() int {
		var count int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*)::int from events where payload->'artifact'->>'id' = $1`, document.ID).Scan(&count); err != nil {
			t.Fatalf("count the events of %s: %v", document.ID, err)
		}
		return count
	}
	before := events()

	for _, version := range []string{"v1", "v2"} {
		if response := removalAt(t, handler, version, document.ID); response.Code != http.StatusNoContent {
			t.Fatalf("delete the marked document at /api/%s: status=%d body=%s, want 204", version, response.Code, response.Body.String())
		}
	}

	var at time.Time
	var by string
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select d.deleted_at, d.deleted_by->>'id', d.delete_count
		from artifacts a join artifact_deletions d on d.artifact_id = a.id where a.id = $1
	`, document.ID).Scan(&at, &by, &count); err != nil {
		t.Fatalf("read the marked document after the deletes: %v", err)
	}
	if !at.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) || by != "bob" || count != 1 {
		t.Fatalf("the mark after the deletes is %s by %s, count %d; want it as it stood: 2026-12-10 by bob, count 1", at, by, count)
	}
	if after := events(); after != before {
		t.Fatalf("the deletes appended %d events of the document, want none", after-before)
	}
}

// A document a database holds marked deleted, on an issue closed since, is answered 204 by either
// delete route before the closed issue's refusal (removeArtifact), and nothing changes: the row,
// the mark and its count, and the document's events stay as they were. The control is the same
// document with its mark cleared, as a restore of a build of the marked delete left it: both
// routes refuse it 409 ISSUE_CLOSED and leave it as it was, so the 204s are the mark's, read
// before the issue's state.
func TestDeleteOfAMarkedDocumentOfAClosedIssueChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "A marked document of a closed issue", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Marked draft")
	markDeleted(t, database, document.ID, 1)
	requireDeletedBy(t, database, document.ID, "user", "alice")
	closeIssue(t, handler, issue.Key)
	held := func() string {
		t.Helper()
		var state string
		if err := database.Pool.QueryRow(context.Background(), `
			select jsonb_build_object(
				'row', (select to_jsonb(a) from artifacts a where a.id = $1::uuid),
				'deletion', (select to_jsonb(d) from artifact_deletions d where d.artifact_id = $1::uuid),
				'events', (select count(*) from events where payload->'artifact'->>'id' = $1::uuid::text))::text
		`, document.ID).Scan(&state); err != nil {
			t.Fatalf("read what the database holds of %s: %v", document.ID, err)
		}
		return state
	}
	before := held()

	for _, version := range []string{"v1", "v2"} {
		if response := removalAt(t, handler, version, document.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("delete the marked document of the closed issue at /api/%s: status=%d body=%s, want 204 and no body",
				version, response.Code, response.Body.String())
		}
	}
	if after := held(); after != before {
		t.Fatalf("the marked document after the deletes is\n%s\nand before them it was\n%s", after, before)
	}

	unmarkDeleted(t, database, document.ID)
	unmarked := held()
	for _, version := range []string{"v1", "v2"} {
		assertRefusedOnClosedIssue(t, "the delete of the unmarked document at /api/"+version, removalAt(t, handler, version, document.ID))
	}
	if after := held(); after != unmarked {
		t.Fatalf("the unmarked document after the refusals is\n%s\nand before them it was\n%s", after, unmarked)
	}
}

// Removing the document the search fill's cursor names leaves the fill's progress row as it was,
// and the boot's fill still runs after it. document_search_backfill holds one row (migration
// 20261101182501), whose artifact_id is the keyset cursor: the highest document id the pass has
// covered, and no row of that document's. A removal that deleted it where the cursor equals the
// removed id would leave the table empty, and store.FillDocumentSearch, which the boot runs before
// the server serves, would then fail its read of the row, so no process could start again.
func TestRemovingTheDocumentTheSearchFillCursorNamesKeepsTheFillsProgressRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, pass := range []struct {
		state string
		done  bool
	}{{"finished", true}, {"running", false}} {
		t.Run("a "+pass.state+" pass", func(t *testing.T) {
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
