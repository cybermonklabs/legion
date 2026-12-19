package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// removeDocument sends DELETE /api/v1/artifacts/{id} as alice, a person whose own credential names
// no actor.
func removeDocument(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+artifactID, nil, "alice")
}

// removedDocument removes an untouched document that must be removed, and fails the test when the
// removal does not answer 204 and no body.
func removedDocument(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	response := removeDocument(t, handler, artifactID)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("remove document %s: status=%d body=%s, want 204 and no body", artifactID, response.Code, response.Body.String())
	}
}

// markDeleted marks the document artifactID deleted by alice as a build of the marked delete left
// it in a database this build then serves: its row of artifact_deletions, deleteCount deletes (one
// more than it held where it held one), and the artifact.removed event that build appended with
// the mark, at the same time and by the same actor, under the owner's next sequence number. A read
// at a past time reads the mark from that event (the artifact_deletions shadow), and the reads of
// the present from the row. No route of this build writes the mark, and this build appends
// artifact.removed only for a removal, which leaves no row to mark, so the tests of how this build
// reads and refuses a marked document write both here.
func markDeleted(t *testing.T, database *store.Store, artifactID string, deleteCount int) {
	t.Helper()
	markHistory(t, database, artifactID, "artifact.removed", `mark as (
		insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', $2 from doc
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by,
			delete_count = greatest(d.delete_count + 1, excluded.delete_count)
		returning artifact_id)`, deleteCount)
}

// unmarkDeleted clears the mark of the document artifactID, keeping its count, as a restore of a
// build of the marked delete left it, with the artifact.restored event that restore appended: the
// control that shows a refusal comes from the mark alone.
func unmarkDeleted(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	markHistory(t, database, artifactID, "artifact.restored", `mark as (
		update artifact_deletions d set deleted_at = null, deleted_by = null from doc
		where d.artifact_id = doc.id and $2::int is not null
		returning d.artifact_id)`, 0)
}

// markHistory runs mark, a statement named mark over the document doc that writes its row of
// artifact_deletions, and appends the eventType event of the document that a build of the marked
// delete appended with it: by alice, at the database's clock, owned as that build owned it (an
// issue's document by the issue, a project's by the document) under the owner's next sequence
// number, its payload the document's row as that build wrote it. It fails the test unless both
// were written.
func markHistory(t *testing.T, database *store.Store, artifactID, eventType, mark string, count int) {
	t.Helper()
	var marked string
	var events int
	if err := database.Pool.QueryRow(context.Background(), `
		with doc as (
			select id, issue_key, kind, name, slug, is_primary, project_key, ref_key, created_at, created_by, session_id
			from artifacts where id = $1::uuid),
		issue_seq as (update issues i set last_seq = i.last_seq + 1 from doc where i.key = doc.issue_key
			returning i.last_seq),
		doc_seq as (update artifacts a set last_seq = a.last_seq + 1 from doc where a.id = doc.id and doc.issue_key is null
			returning a.last_seq),
		`+mark+`,
		event as (insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
			select doc.issue_key, case when doc.issue_key is null then doc.id end,
				coalesce((select last_seq from issue_seq), (select last_seq from doc_seq)), $3,
				'{"kind":"user","id":"alice"}',
				jsonb_build_object('artifact', jsonb_build_object('id', doc.id, 'kind', doc.kind, 'name', doc.name,
					'slug', doc.slug, 'primary', doc.is_primary, 'project', doc.project_key, 'ref_key', doc.ref_key,
					'versions', null, 'issue_key', doc.issue_key, 'created_at', doc.created_at,
					'created_by', doc.created_by, 'session_id', doc.session_id)),
				false, now()
			from doc returning id)
		select coalesce((select artifact_id::text from mark), ''), (select count(*)::int from event)
	`, artifactID, count, eventType).Scan(&marked, &events); err != nil {
		t.Fatalf("write the %s of the document %s as a build of the marked delete wrote it: %v", eventType, artifactID, err)
	}
	if marked != artifactID || events != 1 {
		t.Fatalf("the %s of the document %s wrote the row of %q and %d events, want its own row and one event", eventType, artifactID, marked, events)
	}
}

// emptyDocument makes one of the issue's documents by typing a title: the JSON create with no
// content.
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

// deletedMark is the deleted mark the document's row of artifact_deletions holds: its time and its
// actor, both nil for a live document, one with no row there among them.
func deletedMark(t *testing.T, database *store.Store, artifactID string) (*time.Time, *model.Actor) {
	t.Helper()
	var at *time.Time
	var by []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select d.deleted_at, d.deleted_by from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1`, artifactID).Scan(&at, &by); err != nil {
		t.Fatalf("read the mark of %s: %v", artifactID, err)
	}
	deletedAt, deletedBy, err := model.DeletedPostMark(at, by)
	if err != nil {
		t.Fatalf("decode the mark of %s: %v", artifactID, err)
	}
	return deletedAt, deletedBy
}

// requireDeletedBy fails unless the document's row is marked deleted by the actor of kind and id.
func requireDeletedBy(t *testing.T, database *store.Store, artifactID, kind, id string) {
	t.Helper()
	at, by := deletedMark(t, database, artifactID)
	if at == nil || by == nil || by.Kind != kind || by.ID != id {
		t.Fatalf("the mark of %s is at %v by %+v, want it deleted by %s %s", artifactID, at, by, kind, id)
	}
}

// requireMarkWriteRefused fails unless response is status with code, its message holding each of words.
func requireMarkWriteRefused(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string, words ...string) {
	t.Helper()
	refusal := decodeBody[refusedWrite](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	for _, word := range words {
		if !strings.Contains(refusal.Error, word) {
			t.Fatalf("%s: the refusal %q does not say %q", what, refusal.Error, word)
		}
	}
}

// documentAppendCount is how many stored appends the database holds of a document's room.
func documentAppendCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var appends int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::int from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&appends); err != nil {
		t.Fatalf("count the document's stored appends: %v", err)
	}
	return appends
}

// TestTheTextReadsAnswerTheDocumentsCountOfDeletes: each text route answers delete_count beside
// the markdown: 0 for a document never deleted - the member is there, not omitted - and, for a
// document a database holds marked by a build of the marked delete, the count its row of
// artifact_deletions holds, which is how many times that build deleted it. No route of this build
// raises it, so a page of this build keeps every edit it saved (pending-edits' count rule).
func TestTheTextReadsAnswerTheDocumentsCountOfDeletes(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	live := uploadDocument(t, handler, owner, "design.md", "# Design\n\nWritten in.\n").Artifact
	untouched := emptyDocument(t, handler, issue, "Scratch notes")
	requireCount := func(document model.Artifact, want string) {
		t.Helper()
		for _, route := range []string{
			"/api/v1/artifacts/" + document.ID + "/text",
			owner + "/artifacts/" + document.Slug + "/text",
		} {
			response := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", route, response.Code, response.Body.String())
			}
			answer := decodeBody[map[string]json.RawMessage](t, response)
			if got := string(answer["delete_count"]); got != want {
				t.Fatalf("%s answered delete_count %q, want %s: %s", route, got, want, response.Body.String())
			}
		}
	}

	requireCount(live, "0")
	// A refused removal and a refused restore raise nothing.
	if response := removeDocument(t, handler, live.ID); response.Code != http.StatusConflict {
		t.Fatalf("remove the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+live.ID+"/restores", nil, "alice"); response.Code != http.StatusConflict {
		t.Fatalf("restore the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	requireCount(live, "0")
	requireCount(untouched, "0")

	// A count a build of the marked delete left, with its mark cleared by that build's restore: the
	// row stands with its count and no mark.
	markDeleted(t, database, live.ID, 2)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, live.ID); err != nil {
		t.Fatalf("clear the mark as a restore of that build cleared it: %v", err)
	}
	requireCount(live, "2")
}

// TestADeletedDocumentsRefusalNamesWhoAndWhen: the refusal every route gives a document a
// database holds marked deleted (artifactDeletedError) is answered 410 ARTIFACT_DELETED with the
// mark beside the code and the message - when, and who - and the message names the document, who
// deleted it, when, and that this Dispatch restores no document, and names no restore command, which
// would be refused. It carries Cache-Control: no-store, since a browser keeps a 410 with none as
// fresh for ever. A live document is refused nothing.
func TestADeletedDocumentsRefusalNamesWhoAndWhen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 14, 23, 32, 0, time.UTC)
	document := model.Artifact{ID: "0193b4c2-7d1e-7a00-8000-000000000001", Slug: "design-md", Name: "design.md", Kind: "doc"}
	if refusal := artifactDeletedError(document); refusal != nil {
		t.Fatalf("the refusal of a live document = %v, want none", refusal)
	}
	document.DeletedAt, document.DeletedBy = &at, &model.Actor{Kind: "session", ID: "ses-other"}
	response := httptest.NewRecorder()
	(&server{}).writeHandlerError(response, httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+document.ID, nil),
		artifactDeletedError(document))
	body := decodeBody[struct {
		Code      string      `json:"code"`
		DeletedAt time.Time   `json:"deleted_at"`
		DeletedBy model.Actor `json:"deleted_by"`
		Error     string      `json:"error"`
	}](t, response)
	if response.Code != http.StatusGone || body.Code != apicode.ArtifactDeleted.V1Name() || !body.DeletedAt.Equal(at) ||
		body.DeletedBy.Kind != "session" || body.DeletedBy.ID != "ses-other" {
		t.Fatalf("the refusal answered %d %s, want 410 ARTIFACT_DELETED with the mark", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the refusal's Cache-Control = %q, want no-store", got)
	}
	const want = "artifact design-md (design.md) was deleted by session ses-other at 2026-11-30T14:23:32Z; this Dispatch does not restore documents yet"
	if body.Error != want {
		t.Fatalf("the refusal's message is %q, want %q", body.Error, want)
	}
}

// roomSyncRemovals is the count of envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_removed"}
// on registry, 0 where it holds no such series.
func roomSyncRemovals(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	const prefix = `envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_removed"} `
	for line := range strings.SplitSeq(scrape(t, registry), "\n") {
		if value, found := strings.CutPrefix(line, prefix); found {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

// A removal of an untouched document counts the announcement that closes every process's room of
// it on the server's own registry once its transaction has committed, and a removal whose commit
// Postgres refuses after that announcement (a deferred trigger on the artifact.removed it
// appends) counts nothing.
func TestARemovalCountsItsRoomSyncSendOnceItCommits(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, metrics: registry})
	issue := createInteractionIssue(t, handler, "TEST", "Removed documents", "# Spec\n")
	removed := emptyDocument(t, handler, issue.Key, "Draft notes")
	refused := emptyDocument(t, handler, issue.Key, "Refused notes")
	seedExec(t, database, "the refusal of the second removal at its commit", `
		create function refuse_removal() returns trigger language plpgsql as $$
		begin
			if new.type = 'artifact.removed' and strpos(new.payload::text, '`+refused.ID+`') > 0 then
				raise exception 'the test refuses this removal at its commit';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_removal after insert on events
			deferrable initially deferred for each row execute function refuse_removal();
	`)
	before := roomSyncRemovals(t, registry)

	removedDocument(t, handler, removed.ID)
	if rose := roomSyncRemovals(t, registry) - before; rose != 1 {
		t.Fatalf("the removal raised the dispatch_doc_removed sends by %d, want 1", rose)
	}
	if response := removeDocument(t, handler, refused.ID); response.Code < http.StatusInternalServerError {
		t.Fatalf("the removal refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
	}
	if rose := roomSyncRemovals(t, registry) - before; rose != 1 {
		t.Errorf("after a removal whose commit was refused the dispatch_doc_removed sends rose by %d in all, want the 1 of the committed removal", rose)
	}
}
