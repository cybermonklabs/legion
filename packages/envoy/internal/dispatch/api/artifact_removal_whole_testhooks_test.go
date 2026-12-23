//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
