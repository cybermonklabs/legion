//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func DocumentDeleteOn(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "document-delete")
	if err := os.WriteFile(path, []byte("on\n"), 0o600); err != nil {
		t.Fatalf("enable document delete: %v", err)
	}
	return path
}

func RestoredDocument(t *testing.T, handler http.Handler, artifactID string) model.Artifact {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/restores", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("restore document %s: status=%d body=%s, want 200", artifactID, response.Code, response.Body.String())
	}
	document := DecodeBody[model.Artifact](t, response)
	if document.ID != artifactID || document.DeletedAt != nil || document.DeletedBy != nil {
		t.Fatalf("restore document %s answered %s, want the document live", artifactID, response.Body.String())
	}
	return document
}

func IssueIn(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": "The spec of " + title + ".\n", "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response).Key
}

func RemoveDocument(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+artifactID, nil, "alice")
}

func RemovedDocument(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	response := RemoveDocument(t, handler, artifactID)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("remove document %s: status=%d body=%s, want 204 and no body", artifactID, response.Code, response.Body.String())
	}
}

func MarkDeleted(t testing.TB, database *store.Store, artifactID string, deleteCount int) {
	t.Helper()
	markHistory(t, database, artifactID, "artifact.removed", `mark as (
		insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', $2 from doc
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by,
			delete_count = greatest(d.delete_count + 1, excluded.delete_count)
		returning artifact_id)`, deleteCount)
}

func UnmarkDeleted(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	markHistory(t, database, artifactID, "artifact.restored", `mark as (
		update artifact_deletions d set deleted_at = null, deleted_by = null from doc
		where d.artifact_id = doc.id and $2::int is not null
		returning d.artifact_id)`, 0)
}

func markHistory(t testing.TB, database *store.Store, artifactID, eventType, mark string, count int) {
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

func EmptyDocument(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts",
		map[string]any{"name": name}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("make %q with no content: status=%d body=%s", name, response.Code, response.Body.String())
	}
	made := DecodeBody[UploadedArtifact](t, response)
	if made.Artifact.Kind != "doc" || len(made.Artifact.Versions) != 1 {
		t.Fatalf("%q made = %#v, want one empty document of kind doc", name, made.Artifact)
	}
	return made.Artifact
}

func RoomSyncRemovals(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	const prefix = `envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_removed"} `
	for line := range strings.SplitSeq(Scrape(t, registry), "\n") {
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
