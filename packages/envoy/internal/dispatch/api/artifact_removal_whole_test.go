package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of this file hold this build's delete and restore to legion-envoy-v36.7.0's: both
// delete routes remove only an untouched document of an open issue, whole, as that release does,
// and write no delete mark; both restore routes refuse every restore; and the by-id text read
// answers a document Dispatch does not hold 404 ARTIFACT_TEXT_NOT_FOUND.

// settleDocumentVersion versions a live document as settlement does: inside a transaction joined
// with Docs.Join, the only way a document write runs (replaceDocumentText). Over a document
// nobody typed in it writes nothing, and says so in the result it answers.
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

// removalAt sends DELETE /api/<version>/artifacts/{id} as alice, a person whose own credential
// names no actor.
func removalAt(t *testing.T, handler http.Handler, version, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+artifactID, nil, "alice")
}

// assertRemovalRefused drives a removal through both delete routes that each must refuse, and
// reads the document still whole afterwards, with no delete mark: the same row, with the same
// versions, as the read before the refusals gave.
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

// requireNoDeletionRow fails unless artifact_deletions holds no row for the document: no delete
// mark, and no count of deletes, which a rollback to the release before the mark could not read.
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

// notUntouchedSentence is the sentence a removal refused for reason answers.
func notUntouchedSentence(document model.Artifact, reason string) string {
	return fmt.Sprintf("artifact %s (%s) is not untouched: %s; a document is removed only while it holds nothing",
		document.Slug, document.Name, reason)
}

// assertCitedFromAnAskPartAlone reads the citation of document as the tables hold it: one row of
// ask_block_refs, where a link an ask's option or its answer holds stands, and no row of refs or
// block_refs, which is where every other citation is. A citation in either of those two would
// refuse the removal whatever ask_block_refs held, so this is what makes the case below a test
// of an ask's parts.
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
// a document still has it.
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
// the document holds its uuid in from_id under no key at all, and the re-index queues, which key
// it as (kind, id). An exempt column the catalogue no longer holds fails the census, so the
// exemption cannot outlive the column it is for.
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
	// The re-index queues key a source by (kind, id), the document under its uuid in id, with no
	// column the catalogue reads above, so each is read by name (refs.ForgetDocument settles them).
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
	// The embedding rows key the document by its id as text, and meaning_vectors copies a window's
	// vector under the document as its owner, so each is read by name too.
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

// removedEvent is the payload an artifact.removed event carries: the document as it was.
type removedEvent struct {
	Artifact model.Artifact `json:"artifact"`
}

// A person removes a document of an issue that is still untouched: one made by typing a title and
// never written in. It goes whole - no row of the catalogue names it afterwards, a delete mark
// among them - through either delete route, and the issue keeps its own record of it, because an
// issue document's events are the issue's and carry no artifact id. A document that holds
// anything, or that anything names, is refused 409 ARTIFACT_NOT_UNTOUCHED in words that say which
// test it failed and is still there after the refusal, with no mark; a project's document is not
// removed at all; a credential without the person scope and a closed issue are refused; the
// removal closes the document's editor room once its transaction has committed; and a settlement
// of the document that queued behind the removal for the issue's owner lock reads on only after
// the commit, finds the document gone and ends saying nothing of it. These are the answers of the
// release before the delete mark, which both builds give while a release rolls between them.
func TestAnUntouchedDocumentIsRemovedWholeAndATouchedOneIsRefused(t *testing.T) {
	t.Parallel()
	// The settlement is held back past the run (pastTheRun), so an edit written into a room is
	// still unsettled when the removal reads it. The room case and the queue case below run
	// servers of their own.
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	spec := createInteractionIssue(t, handler, "TEST", "A spec of its own", "# Spec\n\nA passage.\n")
	ctx := context.Background()

	for _, version := range []string{"v1", "v2"} {
		t.Run("the document goes whole at /api/"+version+" and the issue keeps its record of it", func(t *testing.T) {
			issue := titleIssue(t, handler, "A document made by mistake at "+version)
			owner := "/api/v1/issues/" + issue.Key
			document := emptyDocument(t, handler, issue.Key, "Lauch notes")
			reference := "dispatch://" + issue.Key + "/artifact/" + document.Slug

			if response := removalAt(t, handler, version, document.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
				t.Fatalf("remove the untouched document at /api/%s: status=%d body=%s, want 204 and no body",
					version, response.Code, response.Body.String())
			}

			// The issue's document list no longer holds it, nor does the list asked for its
			// deleted documents, and its reference answers nothing: not the read by id, not the
			// read by slug, and not the node the graph resolves.
			for _, path := range []string{owner + "/artifacts", owner + "/artifacts?include_deleted=true"} {
				list := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				if list.Code != http.StatusOK {
					t.Fatalf("list the issue's documents (%s): status=%d body=%s", path, list.Code, list.Body.String())
				}
				for _, listed := range decodeBody[[]model.Artifact](t, list) {
					if listed.ID == document.ID {
						t.Fatalf("%s still holds %s: %s", path, document.ID, list.Body.String())
					}
				}
			}
			for _, gone := range []struct{ what, path string }{
				{what: "the read by id", path: "/api/v1/artifacts/" + document.ID},
				{what: "the read by slug", path: owner + "/artifacts/" + document.Slug},
			} {
				response := dispatchRequest(t, handler, http.MethodGet, gone.path, nil, "alice")
				if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
					t.Fatalf("%s of the removed document: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND",
						gone.what, response.Code, response.Body.String())
				}
			}
			if node := graphRequest(t, handler, url.Values{"to": {reference}}); node.Code == http.StatusOK {
				t.Fatalf("%s still answers a node: %s", reference, node.Body.String())
			}

			// The issue's log holds the removal, carrying the document's name and slug, beside the
			// creation it still holds. Both are the issue's own rows, which carry no artifact id, so
			// the feed reads them with no artifact row behind them.
			var removals []removedEvent
			types := map[string]int{}
			for _, event := range issueEvents(t, handler, issue.Key) {
				types[event.Type]++
				if event.Type != "artifact.removed" {
					continue
				}
				var payload removedEvent
				if err := json.Unmarshal(event.Payload, &payload); err != nil {
					t.Fatalf("decode the artifact.removed payload %s: %v", event.Payload, err)
				}
				removals = append(removals, payload)
			}
			if len(removals) != 1 || removals[0].Artifact.Name != "Lauch notes" || removals[0].Artifact.Slug != document.Slug ||
				removals[0].Artifact.ID != document.ID {
				t.Fatalf("the issue's artifact.removed events = %#v, want one carrying the name and slug of %s", removals, document.ID)
			}
			if types["artifact.created"] == 0 || types["artifact.restored"] != 0 {
				t.Fatalf("the issue's log holds the event types %v, want artifact.created and no artifact.restored", types)
			}
			var ownRows int
			if err := database.Pool.QueryRow(ctx, `
				select count(*)::int from events
				where issue_key = $1 and type in ('artifact.created', 'artifact.removed')
				  and payload->'artifact'->>'id' = $2 and artifact_id is null
			`, issue.Key, document.ID).Scan(&ownRows); err != nil {
				t.Fatalf("count the removed document's own events: %v", err)
			}
			if ownRows != 2 {
				t.Fatalf("the issue holds %d issue-owned events of %s carrying no artifact id, want 2", ownRows, document.ID)
			}

			assertNoRowNamesTheDocument(t, database, document.ID)
		})
	}

	t.Run("a document that holds something, or that something names, is refused", func(t *testing.T) {
		issue := titleIssue(t, handler, "Refused removals")
		owner := "/api/v1/issues/" + issue.Key

		written := uploadDocument(t, handler, owner, "Written notes", "# Notes\n\nA passage.\n").Artifact
		// A document somebody typed in: the write goes into its room, and nothing settles it
		// into a version while this server's settlement is held back, so what it holds is a
		// doc_updates row above the version's cursor - the durable terms the removal reads a
		// room in.
		typed := emptyDocument(t, handler, issue.Key, "Typed notes")
		if _, err := replaceDocumentText(database, deps.Docs, typed.ID, "# Typed\n\nA passage.\n",
			model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("type into the document's room: %v", err)
		}
		commented := emptyDocument(t, handler, issue.Key, "Commented notes")
		asked := emptyDocument(t, handler, issue.Key, "Asked notes")
		approved := emptyDocument(t, handler, issue.Key, "Approved notes")
		reviewed := emptyDocument(t, handler, issue.Key, "Reviewed notes")
		checked := emptyDocument(t, handler, issue.Key, "Checked notes")
		read := emptyDocument(t, handler, issue.Key, "Read notes")
		cited := emptyDocument(t, handler, issue.Key, "Cited notes")
		plan := uploadDocument(t, handler, owner, "plan.md", "# Plan\n").Artifact
		picture := uploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact

		// A comment and an ask of an issue name one of its documents through their anchor and,
		// for an ask written back as a question block, through block_artifact_id: the artifact_id
		// column of each is for a project's documents (comments_one_owner, asks_one_owner), which
		// this route does not remove.
		seedExec(t, database, "a comment anchored in a document", `
			insert into comments (issue_key, author, body, anchor)
			values ($1, '{"kind":"user","id":"alice"}', 'A remark on the notes.', jsonb_build_object('artifact_id', $2::text))
		`, issue.Key, commented.ID)
		seedExec(t, database, "an ask written back as a question block", `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ($1, '{"kind":"user","id":"alice"}', 'Which way?', $2::uuid, 'q1')
		`, issue.Key, asked.ID)
		if requested := sessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+approved.ID+"/approval-requests", map[string]any{"actor": sessionActor()}); requested.Code != http.StatusCreated {
			t.Fatalf("request approval of the empty document: status=%d body=%s", requested.Code, requested.Body.String())
		}
		seedExec(t, database, "a review of a document", `
			insert into artifact_reviews (artifact_id, version, state, actor)
			values ($1::uuid, 1, 'approved', '{"kind":"user","id":"alice"}')
		`, reviewed.ID)
		seedExec(t, database, "a check result naming a document", `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			                           check_version, check_sha256, role, commit_sha, verdict, actor)
			values ($1, $1, $2::uuid, 'c-removal', 1, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
			        '{"kind":"user","id":"alice"}')
		`, issue.Key, checked.ID)
		if marked := dispatchRequest(t, handler, http.MethodPut,
			"/api/v1/me/documents/"+read.ID+"/read", map[string]any{"version": 1}, "alice"); marked.Code != http.StatusOK &&
			marked.Code != http.StatusNoContent {
			t.Fatalf("mark the document read: status=%d body=%s", marked.Code, marked.Body.String())
		}
		createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "See dispatch://" + issue.Key + "/artifact/" + cited.Slug + " for the rest.",
		}, "alice")

		// A document whose block cites another document's, written through block_refs: the citing
		// document's own markdown holds the reference, so the row is the one its indexing wrote.
		blockCited := emptyDocument(t, handler, issue.Key, "Block cited notes")
		uploadDocument(t, handler, owner, "Citing notes",
			"# Citing\n\nSee dispatch://"+issue.Key+"/artifact/"+blockCited.Slug+".\n")

		// A document an ask's option cites: an ask's own refs row holds the links of its question
		// alone (refs/ask_blocks.go), so a link written in an option or in the answer is a row of
		// ask_block_refs and of no other table.
		askCited := emptyDocument(t, handler, issue.Key, "Ask cited notes")
		opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which way?",
			"options": []map[string]string{
				{"label": "The notes' way", "description": "As dispatch://" + issue.Key + "/artifact/" + askCited.Slug + " has it."},
				{"label": "Another way"},
			},
		}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the ask citing %s: status=%d body=%s", askCited.Slug, opened.Code, opened.Body.String())
		}
		assertCitedFromAnAskPartAlone(t, database, askCited)

		// A document that holds a second version, made through the route that names one: a
		// named version of an empty document is a second empty row, so what refuses this
		// removal is the count of versions and no version of it holds a word.
		named := emptyDocument(t, handler, issue.Key, "Named notes")
		if version := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+named.ID+"/versions",
			map[string]any{"summary": "The notes as they stand"}, "alice"); version.Code != http.StatusCreated {
			t.Fatalf("name a version of the empty document: status=%d body=%s", version.Code, version.Body.String())
		}

		// A document row that holds no version at all. No route of Dispatch makes one - every
		// document is made with its first version in the same transaction - so this row is
		// written rather than made. The refusal protects it all the same: a route whose words
		// say it deletes a document holding exactly one empty version must not delete a row
		// that holds none.
		var versionlessID string
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'TEST', 'versionless-md', 'versionless.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text
		`, issue.Key).Scan(&versionlessID); err != nil {
			t.Fatalf("write a document row holding no version: %v", err)
		}
		versionless := readDocument(t, handler, versionlessID)

		for _, refused := range []struct {
			what     string
			document model.Artifact
			reason   string
		}{
			{what: "a document whose version holds words", document: written, reason: "its first version is not empty"},
			{what: "a document that holds a named version as well", document: named, reason: "it holds more than one version"},
			{what: "a document row that holds no version", document: versionless, reason: "it holds no version at all"},
			{what: "a document whose edit has not settled", document: typed, reason: "an edit of it has not settled"},
			{what: "a document a comment points at", document: commented, reason: "a comment points at it"},
			{what: "a document an ask points at", document: asked, reason: "an ask points at it"},
			{what: "a document an approval request points at", document: approved, reason: "an approval request points at it"},
			{what: "a document a review points at", document: reviewed, reason: "a review points at it"},
			{what: "a document a check result points at", document: checked, reason: "a check result points at it"},
			{what: "a document a person has read", document: read, reason: "a person has read it"},
			{what: "a document a comment cites", document: cited, reason: "something in Dispatch links to it"},
			{what: "a document another document's block cites", document: blockCited, reason: "something in Dispatch links to it"},
			{what: "a document an ask's option cites", document: askCited, reason: "something in Dispatch links to it"},
			{what: "a document that plays a role", document: plan, reason: "it plays the " + model.ArtifactRolePlan + " role"},
			{what: "a picture", document: picture, reason: "it is a " + picture.Kind + " and not a document"},
		} {
			assertRemovalRefused(t, handler, database, refused.what, refused.document, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED",
				notUntouchedSentence(refused.document, refused.reason))
		}

		specDocument := readDocument(t, handler, spec.PrimaryArtifactID)
		assertRemovalRefused(t, handler, database, "the issue's spec", specDocument,
			http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", notUntouchedSentence(specDocument, "it is the issue's spec"))
	})

	t.Run("an append in flight while the removal runs refuses it", func(t *testing.T) {
		issue := titleIssue(t, handler, "A document written in mid-removal")
		document := emptyDocument(t, handler, issue.Key, "Raced notes")

		// What a room's batch of browser updates holds on any process while it appends: the
		// document's lock, taken here as the transaction-level form of the session lock that
		// batch's opening pipeline takes (docs/room_appends.go), and the doc_updates row it has
		// written and not committed. Such a writer takes no owner lock, so the issue's owner lock the
		// removal holds does not order it: the room's lock is what does.
		appending, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append in flight: %v", err)
		}
		defer appending.Rollback(context.Background())
		if _, err := appending.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, document.ID); err != nil {
			t.Fatalf("hold the document's room lock: %v", err)
		}
		// The update is the document's own first one over again, which decodes and adds nothing:
		// what the removal reads of it is its version, above the one the document's version was
		// stamped at (docs.Ledger.QueueVersion), which is an edit that has not settled.
		appended, err := appending.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select $1::uuid, max(version) + 1, (array_agg(update order by version desc))[1], true
			from doc_updates where artifact_id = $1::uuid
		`, document.ID)
		if err != nil {
			t.Fatalf("append to the document while the removal runs: %v", err)
		}
		if appended.RowsAffected() != 1 {
			t.Fatalf("the append in flight stored %d rows, want the one row a browser's keystroke stores", appended.RowsAffected())
		}

		removals := make(chan *httptest.ResponseRecorder, 1)
		go func() { removals <- removeDocument(t, handler, document.ID) }()
		// The removal takes the issue's owner lock, reads the refusals the issue's row answers, and
		// then waits for this room's lock.
		waitForDatabaseLocks(t, appending, 1)
		select {
		case answered := <-removals:
			t.Fatalf("the removal answered status=%d body=%s while an append of the document was in flight; it answers only once the append has committed or rolled back",
				answered.Code, answered.Body.String())
		default:
		}

		if err := appending.Commit(ctx); err != nil {
			t.Fatalf("commit the append in flight: %v", err)
		}
		response := awaitResponse(t, removals)
		code, text := refusalOf(t, response)
		sentence := notUntouchedSentence(document, "an edit of it has not settled")
		if response.Code != http.StatusConflict || code != "ARTIFACT_NOT_UNTOUCHED" || text != sentence {
			t.Fatalf("the removal after the append committed: status=%d body=%s, want 409 ARTIFACT_NOT_UNTOUCHED %q",
				response.Code, response.Body.String(), sentence)
		}
		if held := readDocument(t, handler, document.ID); held.ID != document.ID {
			t.Fatalf("the document after the refused removal = %#v, want %s", held, document.ID)
		}
		requireNoDeletionRow(t, database, document.ID)
	})

	t.Run("a project's document is not removed", func(t *testing.T) {
		document := createProjectDocument(t, handler, "TEST", "A project runbook", "# Runbook\n")
		assertRemovalRefused(t, handler, database, "a project's document", document, http.StatusBadRequest, "ARTIFACT_PROJECT_DOCUMENT",
			fmt.Sprintf("artifact %s (%s) belongs to project %s; a project's document is not removed",
				document.Slug, document.Name, document.Project))
	})

	t.Run("the owner's refusals and the person scope come first", func(t *testing.T) {
		issue := titleIssue(t, handler, "A closed issue's document")
		closed := emptyDocument(t, handler, issue.Key, "Closed notes")
		open := titleIssue(t, handler, "Who removes a document")
		scoped := emptyDocument(t, handler, open.Key, "Scoped notes")

		for _, version := range []string{"v1", "v2"} {
			want := apicode.OAuthScopeRequired.V1Name()
			if version == "v2" {
				want = apicode.OAuthScopeRequired.Name()
			}
			// Only a person removes a document, so a session's removal is refused before anything
			// is read: of a document that exists, and of an id that names nothing.
			for _, id := range []string{scoped.ID, "00000000-0000-4000-8000-000000000000"} {
				shared := sessionRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+id, nil)
				if code, _ := refusalOf(t, shared); shared.Code != http.StatusForbidden || code != want {
					t.Fatalf("a shared token's removal of %s at /api/%s: status=%d body=%s, want 403 %s", id, version, shared.Code, shared.Body.String(), want)
				}
			}
		}
		if held := readDocument(t, handler, scoped.ID); held.ID != scoped.ID {
			t.Fatalf("the document after the refused removal = %#v, want %s", held, scoped.ID)
		}
		requireNoDeletionRow(t, database, scoped.ID)

		closeIssue(t, handler, issue.Key)
		assertRefusedOnClosedIssue(t, "a removal", removeDocument(t, handler, closed.ID))
		assertRefusedOnClosedIssue(t, "a removal at /api/v2", removalAt(t, handler, "v2", closed.ID))
		if held := readDocument(t, handler, closed.ID); held.ID != closed.ID {
			t.Fatalf("the closed issue's document after the refusal = %#v, want %s", held, closed.ID)
		}
		requireNoDeletionRow(t, database, closed.ID)
	})

	t.Run("the removal closes the document's room", func(t *testing.T) {
		// A server of its own, whose settlements run on roomClock, a fake clock the case moves, at
		// production's settle delay, and whose document service writes to a log of its own (logs),
		// the one the case reads.
		roomClock, logs := clocktest.New(time.Now()), &storetest.LockedLog{}
		roomHandler, roomDatabase, deps := newTestServer(t, testServerOptions{
			documentClock: roomClock, documentLogger: slog.New(slog.NewTextHandler(logs, nil)),
		})
		documents, ok := deps.Docs.(*docs.Service)
		if !ok {
			t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
		}
		issue := createInteractionIssue(t, roomHandler, "ROOM", "A room of its own", "# Spec\n")
		document := emptyDocument(t, roomHandler, issue.Key, "Room notes")

		// The room loads, and a version pass over it writes nothing, because the document reads
		// as it did: the settlement a typed document gets, over one nobody typed in.
		if text, err := documents.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("read the live document = %q, %v; want the empty document it was made as", text, err)
		}
		version, err := settleDocumentVersion(roomDatabase, documents, document.ID, model.Actor{Kind: "user", ID: "alice"})
		if err != nil || version.Wrote {
			t.Fatalf("the settlement pass over the untouched document wrote %#v (%v); want nothing written", version, err)
		}
		// The room is read live before the removal, so what is said of it after is said of a room
		// that existed.
		if rooms := documents.ResidentRooms(); !slices.Contains(rooms, document.ID) {
			t.Fatalf("this process holds the rooms %v, and not %s, whose room the removal must close", rooms, document.ID)
		}

		removedDocument(t, roomHandler, document.ID)
		// The service's log is read from here on, as it stands once the removal has answered.
		from := logs.Len()

		if rooms := documents.ResidentRooms(); slices.Contains(rooms, document.ID) {
			t.Fatalf("this process still holds the room of the removed document %s: %v", document.ID, rooms)
		}
		// Nothing settles against the row that has gone: the eviction ended what the room had
		// armed. Every settlement the service still had armed at the removal runs now, and each one
		// those arm in their turn (settleArmed), so a timer the eviction left armed has fired, and
		// its settlement returned, before the one read below: no room of the document is loaded
		// again, and the service's log says nothing of the document after the removal.
		settleArmed(t, "the settlements the room's service had armed at the removal to run", roomClock)
		if said := loggedSince(logs, from, document.ID); slices.Contains(documents.ResidentRooms(), document.ID) || said != "" {
			t.Fatalf("the service read the removed document %s again: rooms=%v log=%s",
				document.ID, documents.ResidentRooms(), said)
		}
		assertNoRowNamesTheDocument(t, roomDatabase, document.ID)
	})

	t.Run("a settlement queued behind the removal finds the document gone and says nothing", func(t *testing.T) {
		// A server of its own, whose settlement runs only when the case starts it (SettleNow),
		// so the one settlement queued below is the case's, and whose rooms Quiesce closes. Its
		// document service writes to a log of its own (logs), the one the case reads.
		logs := &storetest.LockedLog{}
		queueHandler, queueDatabase, queueDeps := newTestServer(t, testServerOptions{
			settle: pastTheRun, documentLogger: slog.New(slog.NewTextHandler(logs, nil)),
		})
		documents, ok := queueDeps.Docs.(*docs.Service)
		if !ok {
			t.Fatalf("the test server's document service is %T, which holds no rooms to settle", queueDeps.Docs)
		}
		issue := createInteractionIssue(t, queueHandler, "QUEUE", "A document settled as it goes", "# Spec\n")
		document := emptyDocument(t, queueHandler, issue.Key, "Queued notes")
		if text, err := documents.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("read the live document = %q, %v; want the empty document it was made as", text, err)
		}

		// The issue's owner lock is held, so the two writers queue for it in this order: the
		// removal first, then a settlement that has read the document's row and waits for its
		// owner's lock (lockArtifactOwner). Both wait on the one statement that takes the lock
		// (store.OwnerLockStatement), and each reads the issue's row plainly only in the statement
		// after it. The settlement is under way before the removal deletes anything, and it reads
		// on only after the removal has committed.
		holder, err := queueDatabase.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
		}
		defer holder.Rollback(context.Background())
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}
		// The log is read from before the removal: the settlement reads on as soon as the
		// removal commits, which can be before the removal's request has returned.
		from := logs.Len()
		removal := startRequest(func() *httptest.ResponseRecorder { return removeDocument(t, queueHandler, document.ID) })
		awaitLockWaits(t, ctx, queueDatabase, "the removal never queued for the issue's owner lock", func(waiting func(string) int) bool {
			return waiting(store.OwnerLockStatement) == 1
		})
		documents.SettleNow(document.ID)
		awaitLockWaits(t, ctx, queueDatabase, "the settlement never queued for the issue's owner lock behind the removal", func(waiting func(string) int) bool {
			return waiting(store.OwnerLockStatement) == 2
		})
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let the issue's owner lock go: %v", err)
		}
		testwait.Receive(t, "the removal's answer, once the issue's owner lock went", removal.done)
		if removal.response.Code != http.StatusNoContent {
			t.Fatalf("remove the document: %s, want 204 and no body", removal)
		}
		// Quiesce returns once every settlement under way has ended, so the log read below holds
		// all that the queued one said.
		if err := documents.Quiesce(ctx); err != nil {
			t.Fatalf("wait for the settlements under way: %v", err)
		}
		if before := logs.String()[:from]; !strings.Contains(before, "dispatch: document rooms' limits") {
			t.Fatalf("the log read holds no line the document service wrote before the removal of %s, so it is not the service's log; it read:\n%s",
				document.ID, logs.String())
		}
		if said := loggedSince(logs, from, document.ID); said != "" {
			t.Fatalf("the settlement queued behind the removal of %s went on against the row that has gone:\n%s", document.ID, said)
		}
		if rooms := documents.ResidentRooms(); slices.Contains(rooms, document.ID) {
			t.Fatalf("this process holds a room of the removed document %s: %v", document.ID, rooms)
		}
		assertNoRowNamesTheDocument(t, queueDatabase, document.ID)
	})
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
	// This build refuses a new document named decisions.md (DECISIONS_ARE_NODES), so the document
	// an earlier build made under that name is made here by typing another title and taking the
	// slug and the name an earlier build gave it.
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

// Both restore routes refuse every restore 409 RESTORE_NOT_AVAILABLE and write nothing: the
// restore of a document a database holds marked deleted, whose mark, count, asks and events stay
// as they were, and the restore of a live document. What a restore names that is no document is
// answered first, as it always was: an id Dispatch does not hold 404 ARTIFACT_NOT_FOUND, and a
// picture 400 ARTIFACT_KIND_MISMATCH.
func TestRestoreAnswersRestoreNotAvailable(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "TEST", "Restores withheld", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := uploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	marked := uploadDocument(t, handler, owner, "Marked notes", "# Marked\n\nWritten in.\n").Artifact
	picture := uploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
	seedExec(t, database, "a delete mark an earlier build wrote", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, '2026-12-10T00:00:00Z', '{"kind":"user","id":"bob"}', 1)
	`, marked.ID)
	seedExec(t, database, "an ask the delete withdrew", `
		insert into asks (issue_key, author, question, block_artifact_id, block_id, state, resolution)
		values ($1, '{"kind":"user","id":"alice"}', 'Which way?', $2::uuid, 'q1', 'resolved',
			'{"kind":"document_deleted","reason":"Withdrawn by the delete of Marked notes.","actor":{"kind":"user","id":"bob"},"at":"2026-12-10T00:00:00Z"}')
	`, issue.Key, marked.ID)
	// Everything an earlier build's restore wrote, read whole: the two documents' rows, their nodes' state,
	// every row of artifact_deletions and of the issue's asks, and the database's count of
	// versions, stored updates and events of any type. A refusal that wrote any of them, a version
	// or an event of another type among them, changes this.
	state := func() string {
		var read string
		if err := database.Pool.QueryRow(context.Background(), `
			select concat_ws(E'\n',
				(select string_agg(to_jsonb(a)::text, ',' order by a.id) from artifacts a where a.id = any($1::uuid[])),
				(select string_agg(n.id || ':' || n.state, ',' order by n.id) from graph_nodes n
				 where n.kind = 'artifact' and n.id in (select ref_key from artifacts where id = any($1::uuid[]))),
				(select string_agg(to_jsonb(d)::text, ',' order by d.artifact_id) from artifact_deletions d),
				(select string_agg(to_jsonb(k)::text, ',' order by k.id) from asks k where k.issue_key = $2),
				(select count(*)::text from artifact_versions),
				(select count(*)::text from doc_updates),
				(select count(*)::text from events))
		`, []string{marked.ID, live.ID}, issue.Key).Scan(&read); err != nil {
			t.Fatalf("read what a restore could write: %v", err)
		}
		return read
	}
	before := state()

	for _, version := range []string{"v1", "v2"} {
		for _, restore := range []struct {
			what     string
			id       string
			status   int
			code     string
			sentence string
		}{
			{what: "a document a mark names", id: marked.ID, status: http.StatusConflict, code: "RESTORE_NOT_AVAILABLE",
				sentence: fmt.Sprintf("artifact %s (%s) is not restored: this Dispatch does not restore documents yet", marked.Slug, marked.Name)},
			{what: "a live document", id: live.ID, status: http.StatusConflict, code: "RESTORE_NOT_AVAILABLE",
				sentence: fmt.Sprintf("artifact %s (%s) is not restored: this Dispatch does not restore documents yet", live.Slug, live.Name)},
		} {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+restore.id+"/restores", nil, "alice")
			code, text := refusalOf(t, response)
			if response.Code != restore.status || code != restore.code || text != restore.sentence {
				t.Fatalf("restore %s at /api/%s: status=%d body=%s, want %d %s %q", restore.what, version, response.Code,
					response.Body.String(), restore.status, restore.code, restore.sentence)
			}
		}
		for _, control := range []struct {
			what   string
			id     string
			status int
			code   string
		}{
			{what: "an id Dispatch does not hold", id: "00000000-0000-4000-8000-000000000000", status: http.StatusNotFound, code: "ARTIFACT_NOT_FOUND"},
			{what: "a picture", id: picture.ID, status: http.StatusBadRequest, code: "ARTIFACT_KIND_MISMATCH"},
		} {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+control.id+"/restores", nil, "alice")
			if code, _ := refusalOf(t, response); response.Code != control.status || code != control.code {
				t.Fatalf("restore %s at /api/%s: status=%d body=%s, want %d %s", control.what, version, response.Code,
					response.Body.String(), control.status, control.code)
			}
		}
	}

	if after := state(); after != before {
		t.Fatalf("the refused restores changed the marked document from %s to %s, want nothing written", before, after)
	}
	requireNoDeletionRow(t, database, live.ID)
}

// The by-id text read answers a document Dispatch does not hold 404 ARTIFACT_TEXT_NOT_FOUND - an id
// no document ever had, a document a removal took, and a short id no document carries - and a live
// document's text as it always did. The read of a document's text by its owner and slug keeps 404
// ARTIFACT_NOT_FOUND, which the first upload of a name reads.
func TestByIdTextOfAMissingDocumentAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Texts read by id", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := uploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	removed := emptyDocument(t, handler, issue.Key, "Removed notes")
	removedDocument(t, handler, removed.ID)

	for _, missing := range []struct{ what, id string }{
		{what: "an id no document had", id: "00000000-0000-4000-8000-000000000000"},
		{what: "a removed document", id: removed.ID},
		// A short id is resolved before the handler runs (resolvePathValue); one no document
		// carries is answered there, with the same code and words.
		{what: "a short id no document carries", id: "ffffffff"},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+missing.id+"/text", nil, "alice")
		code, text := refusalOf(t, response)
		const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
		if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
			t.Fatalf("the by-id text of %s: status=%d body=%s, want 404 ARTIFACT_TEXT_NOT_FOUND %q", missing.what, response.Code, response.Body.String(), kept)
		}
	}
	// Every other read and write of a document by its id keeps ARTIFACT_NOT_FOUND: a page of the
	// release before reads a delete's 404 as the removal done.
	for _, other := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/artifacts/" + removed.ID},
		{http.MethodGet, "/api/v2/artifacts/" + removed.ID},
		{http.MethodDelete, "/api/v1/artifacts/" + removed.ID},
		{http.MethodDelete, "/api/v2/artifacts/" + removed.ID},
	} {
		response := dispatchRequest(t, handler, other.method, other.path, nil, "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
			t.Fatalf("%s %s of the removed document: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", other.method, other.path, response.Code, response.Body.String())
		}
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+live.ID+"/text", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the by-id text of a live document: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	bySlug := dispatchRequest(t, handler, http.MethodGet, owner+"/artifacts/"+removed.Slug+"/text", nil, "alice")
	if code, _ := refusalOf(t, bySlug); bySlug.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("the text of the removed document by its slug: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", bySlug.Code, bySlug.Body.String())
	}
}

// Two document services run against one database, as two Dispatch processes do, and both hold a
// room of the same untouched document. The removal goes through the first of them, and both
// rooms close: the removal's own transaction announces it to every process
// (docs.AnnounceDocumentRemoved), so the second process closes its room of a row that has gone
// rather than keeping one whose next append would meet a foreign key that no longer resolves. A
// third process holding a room of a second untouched document while its notification hub is
// between connections closes it once its LISTEN stands again (docs.Service.recheckRemovedRooms,
// docs.roomCatchUps.sweep).
func TestARemovedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	removingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: removingClock})
	removing, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	runDocumentRoomSync(t, database, removing)
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: secondStore, Identity: headerIdentity(secondStore), Clock: holdingClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	runDocumentRoomSync(t, secondStore, holding)

	issue := createInteractionIssue(t, handler, "ROOM", "A document two processes hold", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Room notes")

	var versions int
	var written string
	if err := database.Pool.QueryRow(ctx, `
		select count(*)::int, coalesce(string_agg(coalesce(markdown, ''), ''), '')
		from artifact_versions where artifact_id = $1::uuid
	`, document.ID).Scan(&versions, &written); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	if versions != 1 || written != "" {
		t.Fatalf("the document holds %d versions carrying %q; want the one empty version typing a title makes", versions, written)
	}

	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+document.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	for _, process := range []struct {
		what    string
		service *docs.Service
		clock   *clocktest.Fake
	}{
		{what: "the removing process", service: removing, clock: removingClock},
		{what: "the second process", service: holding, clock: holdingClock},
	} {
		if text, err := process.service.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("%s reads the live document as %q, %v; want the empty document it was made as", process.what, text, err)
		}
		awaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the removal must close (the rooms it holds)", process.what, document.ID),
			func() ([]string, bool) {
				rooms := process.service.ResidentRooms()
				return rooms, slices.Contains(rooms, document.ID)
			}, process.clock)
	}

	removedDocument(t, handler, document.ID)

	testwait.Until(t, fmt.Sprintf("the second process to close its room of the removed document %s, whose next append "+
		"meets a foreign key that no longer resolves (the rooms it holds)", document.ID), func() ([]string, bool) {
		rooms := holding.ResidentRooms()
		return rooms, !slices.Contains(rooms, document.ID)
	})
	if rooms := removing.ResidentRooms(); slices.Contains(rooms, document.ID) {
		t.Fatalf("the removing process still holds the room of %s: %v", document.ID, rooms)
	}
	waitForDocumentConnectionClose(t, connection)
	settleArmed(t, "the settlements the two processes had armed at the removal to run", removingClock, holdingClock)
	if documentAppendCount(t, database, document.ID) > 0 ||
		slices.Contains(holding.ResidentRooms(), document.ID) ||
		slices.Contains(removing.ResidentRooms(), document.ID) {
		t.Fatalf("after the removal of %s the store holds %d appends of it, the second process the rooms %v and the removing process %v",
			document.ID, documentAppendCount(t, database, document.ID), holding.ResidentRooms(), removing.ResidentRooms())
	}
	assertNoRowNamesTheDocument(t, database, document.ID)

	untouched := emptyDocument(t, handler, issue.Key, "Notes a third process holds")
	thirdStore := storetest.SecondProcess(t, database)
	third := docs.New(docs.Deps{Store: thirdStore, Identity: headerIdentity(thirdStore), Settle: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), third) })
	through := make(chan struct{})
	var dials atomic.Int32
	dial := documentListenerDial(thirdStore, third)
	listening := runDocumentRoomSyncDialing(t, third, func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	})

	thirdServer := httptest.NewServer(http.HandlerFunc(third.ServeHTTP))
	testcleanup.Add(t, thirdServer.Close)
	thirdConnection, thirdResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(thirdServer.URL, "http")+"/ws/doc/"+untouched.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the third process: response=%#v err=%v", thirdResponse, err)
	}
	testcleanup.Add(t, func() { _ = thirdConnection.Close() })
	if text, err := third.Text(ctx, untouched.ID); err != nil || text != "" {
		t.Fatalf("the third process reads the live document as %q, %v; want the empty document it was made as", text, err)
	}
	testwait.Until(t, fmt.Sprintf("the third process to hold a room of %s, whose room the removal must close (the rooms it holds)", untouched.ID),
		func() ([]string, bool) {
			rooms := third.ResidentRooms()
			return rooms, slices.Contains(rooms, untouched.ID)
		})

	removedDocument(t, handler, untouched.ID)

	close(through)
	testwait.Receive(t, "the third process's listener hub to listen after the test let its dial through", listening)
	testwait.Until(t, fmt.Sprintf("the third process, whose hub was between connections when %s was removed, to close "+
		"its room of it once its LISTEN stood again (the rooms it holds)", untouched.ID), func() ([]string, bool) {
		rooms := third.ResidentRooms()
		return rooms, !slices.Contains(rooms, untouched.ID)
	})
	assertNoRowNamesTheDocument(t, database, untouched.ID)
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
			if _, err := database.FillDocumentSearch(ctx); err != nil {
				t.Errorf("the boot's fill after the removal of the document its cursor names: %v", err)
			}
		})
	}
}

// Removing a document takes every lens on it to gone, and all that stands under each, in the
// transaction that deletes the document's row: a lens on a document that is no more would read
// live with nothing to stand on. On the settle rig, alice makes a document of the spec's issue by
// typing a title and writes nothing in it, invokes a trade-off analysis LD on it with one finding
// FD, and the second agent invokes a lens LH on FD, reserved for itself, which alice may not see.
// Her DELETE /api/v1/artifacts/{id} answers 204, and the row of each of LD, FD and LH reads gone,
// written by the transaction that deleted the document's row (each row's xmin is that
// transaction's). Her reads of LD, and the second agent's of LH, each answer what the read of a
// lens nobody wrote answers, 404 NOT_FOUND.
func TestRemovingADocumentTakesEveryLensOnItGone(t *testing.T) {
	t.Parallel()
	settle := newSettleRig(t)
	document := emptyDocument(t, settle.handler, settle.issue.Key, "Notes nobody wrote.md")
	address := "dispatch://" + settle.issue.Key + "/artifact/" + document.Slug
	ld := settle.invoke(t, "alice's trade-off analysis LD on the document", settle.asAlice, map[string]any{
		"on": address, "kind": "trade-off", "findings": []string{"FD, the one finding of LD."},
	})
	fd := ld.Findings[0]
	lh := settle.invoke(t, "the second agent's lens LH on FD", settle.asSecond, map[string]any{
		"on": fd.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})

	removedDocument(t, settle.handler, document.ID)
	removal := rowWriter(t, settle.database, address)
	for _, node := range []string{ld.Address, fd.Address, lh.Address} {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateGone {
			t.Errorf("after DELETE /api/v1/artifacts/%s, %s reads %s, want gone with the document it stood on", document.ID, node, state)
		}
		if writer := rowWriter(t, settle.database, node); writer != removal {
			t.Errorf("after DELETE /api/v1/artifacts/%s, the row of %s was last written by transaction %s, and the document's node %s by %s: want both by the removal's one transaction",
				document.ID, node, writer, address, removal)
		}
	}
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after DELETE /api/v1/artifacts/%s, %s answers %s to %s, want 404 NOT_FOUND as for a lens nobody wrote",
			document.ID, read, status, login)
	}, lensReader{"alice", settle.asAlice, ld}, lensReader{"the second agent", settle.asSecond, lh})
}

// A removal that commits after the by-id text read has read the document but before it reads the
// document's count of deletes leaves that second read with no row (pgx.ErrNoRows). The by-id read
// answers it 404 ARTIFACT_TEXT_NOT_FOUND with the words that the browser's saved edits are kept, as
// it answers a document it never found, and not 404 NOT_FOUND. The read by owner and slug keeps the
// error as it was, and an error that is no missing row stays what it was.
func TestAByIdTextReadWhoseDocumentGoesMidReadAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	gone := fmt.Errorf("read the document's count of deletes: %w", pgx.ErrNoRows)
	byID := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/text", nil)
	response := httptest.NewRecorder()
	(&server{}).writeHandlerError(response, byID, textNotFound(byID, gone))
	code, text := refusalOf(t, response)
	const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
	if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
		t.Fatalf("the by-id read of a document whose row went mid-read answered %d %s, want 404 ARTIFACT_TEXT_NOT_FOUND %q",
			response.Code, response.Body.String(), kept)
	}
	bySlug := httptest.NewRequest(http.MethodGet, "/api/v1/issues/CORE-1/artifacts/notes-md/text", nil)
	bySlug.SetPathValue("slug", "notes-md")
	if err := textNotFound(bySlug, gone); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the slug read's missing row became %v, want the error as it was", err)
	}
	other := errors.New("the database went away")
	if err := textNotFound(byID, other); err != other {
		t.Fatalf("an error that is no missing row became %v, want it as it was", err)
	}
}

// A removal of an untouched document that holds embedded windows leaves no window of it and no
// meaning_vectors copy of one. A document made by typing a title holds no block, so its windows
// are written here as the embedding queue writes a document's: two document_block rows keyed by
// the document's id, each with a vector, which the store's own triggers copy into meaning_vectors.
// The removal clears the document's windows in its transaction, and the statement-level delete
// trigger of embeddings (meaning_vectors_delete) takes each copy with its window. The control runs
// the same removal with that trigger disabled: the windows go and their copies stay, so a copy the
// trigger did not take would fail the first case.
func TestARemovalLeavesNoMeaningVectorCopyOfTheDocumentsWindows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		disable         bool
		windows, copies int
	}{
		{name: "the removal", windows: 0, copies: 0},
		{name: "the removal with meaning_vectors_delete disabled", disable: true, windows: 0, copies: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "MEAN", "Windows of a removed document", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Windowed notes")
			seedExec(t, database, "two embedded windows of the document", `
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'document_block', $1 || '#b' || g, 'text ' || g, 'h' || g, 'h' || g,
				       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
				  from generate_series(1, 2) g
			`, document.ID)
			held := func() (windows, copies int) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `
					select (select count(*)::int from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
					       (select count(*)::int from meaning_vectors where kind = 'document_block' and owner_id = $1)
				`, document.ID).Scan(&windows, &copies); err != nil {
					t.Fatalf("count the windows and copies of %s: %v", document.ID, err)
				}
				return windows, copies
			}
			if windows, copies := held(); windows != 2 || copies != 2 {
				t.Fatalf("before the removal %s holds %d windows and %d meaning_vectors copies, want 2 and 2", document.ID, windows, copies)
			}
			if row.disable {
				seedExec(t, database, "meaning_vectors_delete disabled", `alter table embeddings disable trigger meaning_vectors_delete`)
			}

			removedDocument(t, handler, document.ID)

			if windows, copies := held(); windows != row.windows || copies != row.copies {
				t.Fatalf("after %s %s holds %d windows and %d meaning_vectors copies, want %d and %d",
					row.name, document.ID, windows, copies, row.windows, row.copies)
			}
		})
	}
}
