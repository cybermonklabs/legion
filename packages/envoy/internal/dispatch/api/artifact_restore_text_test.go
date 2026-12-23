package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of this file hold both restore routes to refusing every restore, and the by-id text
// read to answering a document Dispatch does not hold 404 ARTIFACT_TEXT_NOT_FOUND. The removal
// they read through is in artifact_removal_whole_test.go.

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

// A removal that commits after the by-id text read has read the document but before it reads the
// document's count of deletes leaves that second read with no row (pgx.ErrNoRows). The by-id read
// answers it 404 ARTIFACT_TEXT_NOT_FOUND with the words that the browser's saved edits are kept, as
// it answers a document it never found, and not 404 NOT_FOUND (textNotFound, which only
// getArtifactTextByID applies; the read by owner and slug maps no error, and its 404
// ARTIFACT_NOT_FOUND is TestByIdTextOfAMissingDocumentAnswersTextNotFound's). An error that is no
// missing row stays what it was.
// If this test fails because it is brittle, delete it.
func TestAByIdTextReadWhoseDocumentGoesMidReadAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	gone := fmt.Errorf("read the document's count of deletes: %w", pgx.ErrNoRows)
	byID := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/text", nil)
	response := httptest.NewRecorder()
	(&server{}).writeHandlerError(response, byID, textNotFound(gone))
	code, text := refusalOf(t, response)
	const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
	if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
		t.Fatalf("the by-id read of a document whose row went mid-read answered %d %s, want 404 ARTIFACT_TEXT_NOT_FOUND %q",
			response.Code, response.Body.String(), kept)
	}
	other := errors.New("the database went away")
	if err := textNotFound(other); err != other {
		t.Fatalf("an error that is no missing row became %v, want it as it was", err)
	}
}

// A restore is a lookup and holds no write path: it reads the document's row and answers, and
// takes no owner's lock. While another transaction holds the issue's owner lock, a restore of
// the issue's document, at /api/v1 and at /api/v2, still answers 409 RESTORE_NOT_AVAILABLE, and an
// id Dispatch does not hold 404 ARTIFACT_NOT_FOUND. The control is a write that does take that
// lock, the removal of an untouched document of the same issue, which waits until the lock goes.
func TestARestoreIsAnsweredWhileTheDocumentsOwnerLockIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Restores beside a held lock", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := uploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	untouched := emptyDocument(t, handler, issue.Key, "Untouched notes")

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	removal := startRequest(func() *httptest.ResponseRecorder { return removeDocument(t, handler, untouched.ID) })

	for _, version := range []string{"v1", "v2"} {
		for _, restore := range []struct {
			what, id, code string
			status         int
		}{
			{what: "a live document", id: live.ID, status: http.StatusConflict, code: "RESTORE_NOT_AVAILABLE"},
			{what: "an id Dispatch does not hold", id: "00000000-0000-4000-8000-000000000000", status: http.StatusNotFound, code: "ARTIFACT_NOT_FOUND"},
		} {
			pending := startRequest(func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+restore.id+"/restores", nil, "alice")
			})
			testwait.Receive(t, fmt.Sprintf("the restore of %s at /api/%s, while the issue's owner lock is held", restore.what, version), pending.done)
			if code, _ := refusalOf(t, pending.response); pending.response.Code != restore.status || code != restore.code {
				t.Fatalf("restore %s at /api/%s: status=%d body=%s, want %d %s", restore.what, version,
					pending.response.Code, pending.response.Body.String(), restore.status, restore.code)
			}
		}
	}
	if removal.finished() {
		t.Fatalf("the removal answered %s while the issue's owner lock was held, want it waiting on the lock", removal)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the issue's owner lock go: %v", err)
	}
	testwait.Receive(t, "the removal's answer, once the issue's owner lock went", removal.done)
	if removal.response.Code != http.StatusNoContent {
		t.Fatalf("the removal after the lock went: %s, want 204", removal)
	}
}
