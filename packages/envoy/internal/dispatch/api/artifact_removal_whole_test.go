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

<<<<<<< ours
// The removal's delete of the artifact row takes a retirement row with it, as it takes the other
// cascading rows.
||||||| base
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

		blockCited := emptyDocument(t, handler, issue.Key, "Block cited notes")
		uploadDocument(t, handler, owner, "Citing notes",
			"# Citing\n\nSee dispatch://"+issue.Key+"/artifact/"+blockCited.Slug+".\n")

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

		named := emptyDocument(t, handler, issue.Key, "Named notes")
		if version := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+named.ID+"/versions",
			map[string]any{"summary": "The notes as they stand"}, "alice"); version.Code != http.StatusCreated {
			t.Fatalf("name a version of the empty document: status=%d body=%s", version.Code, version.Body.String())
		}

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

		appending, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append in flight: %v", err)
		}
		defer appending.Rollback(context.Background())
		if _, err := appending.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, document.ID); err != nil {
			t.Fatalf("hold the document's room lock: %v", err)
		}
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

		if text, err := documents.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("read the live document = %q, %v; want the empty document it was made as", text, err)
		}
		version, err := settleDocumentVersion(roomDatabase, documents, document.ID, model.Actor{Kind: "user", ID: "alice"})
		if err != nil || version.Wrote {
			t.Fatalf("the settlement pass over the untouched document wrote %#v (%v); want nothing written", version, err)
		}
		if rooms := documents.ResidentRooms(); !slices.Contains(rooms, document.ID) {
			t.Fatalf("this process holds the rooms %v, and not %s, whose room the removal must close", rooms, document.ID)
		}

		removedDocument(t, roomHandler, document.ID)
		from := logs.Len()

		if rooms := documents.ResidentRooms(); slices.Contains(rooms, document.ID) {
			t.Fatalf("this process still holds the room of the removed document %s: %v", document.ID, rooms)
		}
		settleArmed(t, "the settlements the room's service had armed at the removal to run", roomClock)
		if said := loggedSince(logs, from, document.ID); slices.Contains(documents.ResidentRooms(), document.ID) || said != "" {
			t.Fatalf("the service read the removed document %s again: rooms=%v log=%s",
				document.ID, documents.ResidentRooms(), said)
		}
		assertNoRowNamesTheDocument(t, roomDatabase, document.ID)
	})

	t.Run("a settlement queued behind the removal finds the document gone and says nothing", func(t *testing.T) {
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

		holder, err := queueDatabase.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
		}
		defer holder.Rollback(context.Background())
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}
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
=======
func TestAnUntouchedDocumentIsRemovedWholeAndATouchedOneIsRefused(t *testing.T) {
	t.Parallel()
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

		blockCited := emptyDocument(t, handler, issue.Key, "Block cited notes")
		uploadDocument(t, handler, owner, "Citing notes",
			"# Citing\n\nSee dispatch://"+issue.Key+"/artifact/"+blockCited.Slug+".\n")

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

		named := emptyDocument(t, handler, issue.Key, "Named notes")
		if version := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+named.ID+"/versions",
			map[string]any{"summary": "The notes as they stand"}, "alice"); version.Code != http.StatusCreated {
			t.Fatalf("name a version of the empty document: status=%d body=%s", version.Code, version.Body.String())
		}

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

		appending, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append in flight: %v", err)
		}
		defer appending.Rollback(context.Background())
		if _, err := appending.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, document.ID); err != nil {
			t.Fatalf("hold the document's room lock: %v", err)
		}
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

		if text, err := documents.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("read the live document = %q, %v; want the empty document it was made as", text, err)
		}
		version, err := settleDocumentVersion(roomDatabase, documents, document.ID, model.Actor{Kind: "user", ID: "alice"})
		if err != nil || version.Wrote {
			t.Fatalf("the settlement pass over the untouched document wrote %#v (%v); want nothing written", version, err)
		}
		if rooms := documents.ResidentRooms(); !slices.Contains(rooms, document.ID) {
			t.Fatalf("this process holds the rooms %v, and not %s, whose room the removal must close", rooms, document.ID)
		}

		removedDocument(t, roomHandler, document.ID)
		from := logs.Len()

		if rooms := documents.ResidentRooms(); slices.Contains(rooms, document.ID) {
			t.Fatalf("this process still holds the room of the removed document %s: %v", document.ID, rooms)
		}
		settleArmed(t, "the settlements the room's service had armed at the removal to run", roomClock)
		if said := loggedSince(logs, from, document.ID); slices.Contains(documents.ResidentRooms(), document.ID) || said != "" {
			t.Fatalf("the service read the removed document %s again: rooms=%v log=%s",
				document.ID, documents.ResidentRooms(), said)
		}
		assertNoRowNamesTheDocument(t, roomDatabase, document.ID)
	})

	t.Run("a settlement queued behind the removal finds the document gone and says nothing", func(t *testing.T) {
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

		holder, err := queueDatabase.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
		}
		defer holder.Rollback(context.Background())
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}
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

>>>>>>> theirs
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
