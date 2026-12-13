package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// fileVersionRow is one row of artifact_versions as a file's delete leaves it: its number, size
// and type, whether it holds bytes, its hash, and its deleted mark.
type fileVersionRow struct {
	Number    int
	Size      *int
	MIME      *string
	Bytes     bool
	SHA256    *string
	DeletedAt *time.Time
	DeletedBy *model.Actor
}

// fileVersionRows is every row of artifact_versions of the artifact, in number order.
func fileVersionRows(t *testing.T, database *store.Store, artifactID string) []fileVersionRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select v.number, v.size, v.mime, v.content is not null, v.sha256, d.deleted_at, d.deleted_by
		from artifact_versions v left join artifact_version_deletions d on d.version_id = v.id
		where v.artifact_id = $1 order by v.number
	`, artifactID)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", artifactID, err)
	}
	defer rows.Close()
	var versions []fileVersionRow
	for rows.Next() {
		var version fileVersionRow
		var deletedBy []byte
		if err := rows.Scan(&version.Number, &version.Size, &version.MIME, &version.Bytes, &version.SHA256,
			&version.DeletedAt, &deletedBy); err != nil {
			t.Fatalf("read a version of %s: %v", artifactID, err)
		}
		if version.DeletedAt, version.DeletedBy, err = model.DeletedPostMark(version.DeletedAt, deletedBy); err != nil {
			t.Fatalf("decode the mark of version %d of %s: %v", version.Number, artifactID, err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions of %s: %v", artifactID, err)
	}
	return versions
}

// requireTombstone fails unless deleted is live, as it stood before, made a tombstone by the
// actor of kind and id: its number, size and type kept, no bytes and no hash, and the mark set
// within the last hour.
func requireTombstone(t *testing.T, what string, live, deleted fileVersionRow, kind, id string) {
	t.Helper()
	if deleted.Number != live.Number || deleted.Size == nil || live.Size == nil || *deleted.Size != *live.Size ||
		deleted.MIME == nil || live.MIME == nil || *deleted.MIME != *live.MIME {
		t.Fatalf("%s: the tombstone is %+v, want the number, size and type of %+v", what, deleted, live)
	}
	if deleted.Bytes || deleted.SHA256 != nil {
		t.Fatalf("%s: the tombstone holds bytes %t and hash %v, want neither", what, deleted.Bytes, deleted.SHA256)
	}
	if deleted.DeletedAt == nil || time.Since(*deleted.DeletedAt) > time.Hour || deleted.DeletedBy == nil ||
		deleted.DeletedBy.Kind != kind || deleted.DeletedBy.ID != id {
		t.Fatalf("%s: the tombstone's mark is at %v by %+v, want it deleted now by %s %s", what, deleted.DeletedAt, deleted.DeletedBy, kind, id)
	}
}

// owedRemovals is every row of artifact_object_removals: its hash, and whether a pass removed its
// object (removed_at set).
func owedRemovals(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select sha256, removed_at is not null from artifact_object_removals`)
	if err != nil {
		t.Fatalf("read the owed removals: %v", err)
	}
	removals := map[string]bool{}
	for rows.Next() {
		var sha string
		var removed bool
		if err := rows.Scan(&sha, &removed); err != nil {
			t.Fatalf("read an owed removal: %v", err)
		}
		removals[sha] = removed
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owed removals: %v", err)
	}
	return removals
}

// removalPayload is an artifact.removed payload as a file's delete writes it: the artifact as it
// stood, and the number of the version deleted, absent for the whole file.
type removalPayload struct {
	Artifact map[string]json.RawMessage `json:"artifact"`
	Version  *int                       `json:"version"`
}

// decodeRemoval reads the payload of event, failing the test where it holds no artifact.
func decodeRemoval(t *testing.T, event documentMarkEvent) removalPayload {
	t.Helper()
	var payload removalPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.Artifact == nil {
		t.Fatalf("decode the artifact.removed payload %s: %v", event.Payload, err)
	}
	return payload
}

// requireDeleteAnswered fails unless response is the 204 and no body a delete answers.
func requireDeleteAnswered(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("%s: status=%d body=%s, want 204 and no body", what, response.Code, response.Body.String())
	}
}

// TestFileDeleteIndex: the index the removal pass reads whether a live version holds a hash
// through is in the catalogue, over artifact_versions' sha256 and only where it is not null, so it
// holds no deleted version and no document's version.
func TestFileDeleteIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var definition string
	if err := database.Pool.QueryRow(context.Background(), `
		select indexdef from pg_indexes where tablename = 'artifact_versions' and indexname = 'artifact_versions_sha256'
	`).Scan(&definition); err != nil {
		t.Fatalf("read the index artifact_versions_sha256 from pg_indexes: %v", err)
	}
	if !strings.Contains(definition, "(sha256)") || !strings.HasSuffix(definition, "WHERE (sha256 IS NOT NULL)") {
		t.Fatalf("artifact_versions_sha256 is %q, want an index on (sha256) WHERE (sha256 IS NOT NULL)", definition)
	}
}

// TestFileDeleteWholeFile: the delete of a file, an issue's at /api/v1 and a project's image at
// /api/v2, makes each of its two versions a tombstone - its number, size and type kept, no bytes
// and no hash, the mark of who deleted it and when - owes the removal of each hash they held,
// appends one artifact.removed with the file as it stood and no version, to the issue's history
// or to the project file's own events, and writes no mark on the file's own row. The row read
// carries the mark of its newest version (docs.ArtifactColumns), which fileDeletedError refuses
// in the words of the spec, naming no restore. A second delete answers 204 at both versions,
// changes nothing and appends no event.
func TestFileDeleteWholeFile(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createInteractionIssue(t, handler, "WHOLE", "Files deleted whole", "The spec.\n").Key
	for _, row := range []struct {
		what, version, owner, name, contentType string
		contents                                [][]byte
	}{
		{"an issue's file", "v1", "/api/v1/issues/" + issue, "log.txt", "text/plain",
			[][]byte{[]byte("The first log.\n"), []byte("The second log.\n")}},
		{"a project's image", "v2", "/api/v1/projects/WHOLE", "diagram.png", "image/png",
			[][]byte{pngBytes("first pixels"), pngBytes("second pixels")}},
	} {
		t.Run(row.what, func(t *testing.T) {
			file := uploadVersions(t, handler, row.owner, row.name, row.contentType, row.contents...)
			before := fileVersionRows(t, database, file.ID)
			if len(before) != 2 || before[0].SHA256 == nil || before[1].SHA256 == nil || before[0].DeletedAt != nil {
				t.Fatalf("the file's versions before the delete are %+v, want two live ones holding their hashes", before)
			}

			requireDeleteAnswered(t, "delete "+row.what+" at /api/"+row.version,
				dispatchRequest(t, handler, http.MethodDelete, "/api/"+row.version+"/artifacts/"+file.ID, nil, "alice"))

			after := fileVersionRows(t, database, file.ID)
			if len(after) != 2 {
				t.Fatalf("the file holds %d versions after its delete, want its two rows kept: %+v", len(after), after)
			}
			for index := range after {
				requireTombstone(t, fmt.Sprintf("version %d", index+1), before[index], after[index], "user", "alice")
			}
			owed := owedRemovals(t, database)
			for index, content := range row.contents {
				if removed, held := owed[files.SHA256(content)]; !held || removed {
					t.Fatalf("the hash of version %d is owed %t, removed %t, want it owed: %v", index+1, held, removed, owed)
				}
			}
			if at, by := deletedMark(t, database, file.ID); at != nil || by != nil {
				t.Fatalf("the file's own row is marked at %v by %+v, want no mark on it: a file's mark is its versions'", at, by)
			}

			removals := documentMarkEvents(t, database, "artifact.removed", file.ID)
			if len(removals) != 1 || removals[0].Actor.Kind != "user" || removals[0].Actor.ID != "alice" {
				t.Fatalf("the artifact.removed events of the file are %+v, want one by alice", removals)
			}
			if file.IssueKey != nil && (removals[0].IssueKey == nil || *removals[0].IssueKey != issue || removals[0].ArtifactID != nil) {
				t.Fatalf("the issue file's artifact.removed is %+v, want it on %s's history", removals[0], issue)
			}
			if file.IssueKey == nil && (removals[0].IssueKey != nil || removals[0].ArtifactID == nil || *removals[0].ArtifactID != file.ID) {
				t.Fatalf("the project file's artifact.removed is %+v, want it among the file's own events", removals[0])
			}
			payload := decodeRemoval(t, removals[0])
			if payload.Version != nil || string(payload.Artifact["id"]) != `"`+file.ID+`"` ||
				payload.Artifact["deleted_at"] != nil || payload.Artifact["deleted_by"] != nil {
				t.Fatalf("the artifact.removed payload is %s, want the file as it stood, with no mark and no version", removals[0].Payload)
			}

			read, err := loadArtifactRowByID(context.Background(), database.Pool, file.ID)
			if err != nil {
				t.Fatalf("read the deleted file's row: %v", err)
			}
			if read.DeletedAt == nil || !read.DeletedAt.Equal(*after[1].DeletedAt) || read.DeletedBy == nil || read.DeletedBy.ID != "alice" {
				t.Fatalf("the deleted file's row reads the mark at %v by %+v, want its newest version's, at %v by alice",
					read.DeletedAt, read.DeletedBy, after[1].DeletedAt)
			}
			if refusal := artifactDeletedError(read); refusal != nil {
				t.Fatalf("artifactDeletedError refuses the deleted file (%v), want it to refuse a document alone", refusal)
			}
			want := row.name + " was deleted by user alice at " + read.DeletedAt.UTC().Format(time.RFC3339) + "."
			if refusal := fileDeletedError(read); refusal == nil || refusal.Error() != want {
				t.Fatalf("fileDeletedError of the deleted file = %v, want %q", refusal, want)
			}

			for _, version := range []string{"v1", "v2"} {
				requireDeleteAnswered(t, "a second delete at /api/"+version,
					dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+file.ID, nil, "alice"))
			}
			if again := fileVersionRows(t, database, file.ID); !equalVersionRows(again, after) {
				t.Fatalf("a second delete changed the versions: %+v, want %+v", again, after)
			}
			if removals := documentMarkEvents(t, database, "artifact.removed", file.ID); len(removals) != 1 {
				t.Fatalf("the file holds %d artifact.removed events after the second deletes, want the first one", len(removals))
			}
		})
	}
}

// equalVersionRows reports whether two reads of a file's versions are the same rows.
func equalVersionRows(left, right []fileVersionRow) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		a, b := left[index], right[index]
		if a.Number != b.Number || a.Bytes != b.Bytes || (a.SHA256 == nil) != (b.SHA256 == nil) ||
			(a.SHA256 != nil && *a.SHA256 != *b.SHA256) || (a.DeletedAt == nil) != (b.DeletedAt == nil) ||
			(a.DeletedAt != nil && !a.DeletedAt.Equal(*b.DeletedAt)) {
			return false
		}
	}
	return true
}

// TestFileDeleteOneVersion: DELETE …/versions/{number} deletes version 1 of a file of two: its
// row becomes a tombstone, its hash is owed, and one artifact.removed names the file and the
// version; version 2 is untouched and still serves its bytes, and the file reads live. The
// version's own read carries its mark, which fileVersionDeletedError refuses 410 with the version
// beside the mark, in the spec's words. The refusals come first and write nothing, at both
// versions of the API: the latest live version 409 ARTIFACT_VERSION_LATEST, saying to upload a
// new version first or to delete the whole file; a document's version 409
// ARTIFACT_VERSION_DOCUMENT, live or deleted; a number the file does not have 404
// VERSION_NOT_FOUND; a number no version can have 400 INVALID_VERSION. A second delete of the
// version answers 204 and appends no event.
func TestFileDeleteOneVersion(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createInteractionIssue(t, handler, "ONEV", "A file's earlier version deleted", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	contents := [][]byte{[]byte("The words that must go.\n"), []byte("The words that replaced them.\n")}
	file := uploadVersions(t, handler, owner, "rubric.txt", "text/plain", contents...)
	document := uploadDocument(t, handler, owner, "notes.md", "# Notes\n\nOne.\n").Artifact
	deletedDocument := uploadDocument(t, handler, owner, "gone.md", "# Gone\n\nOne.\n").Artifact
	removedDocument(t, handler, deletedDocument.ID)
	before := fileVersionRows(t, database, file.ID)

	versionPath := func(version, id, number string) string {
		return "/api/" + version + "/artifacts/" + id + "/versions/" + number
	}
	for _, version := range []string{"v1", "v2"} {
		for _, refused := range []struct {
			what, id, number string
			status           int
			code             apicode.Code
			words            []string
		}{
			{"the latest live version", file.ID, "2", http.StatusConflict, apicode.ArtifactVersionLatest,
				[]string{"upload a new version first", "delete the whole file"}},
			{"a live document's version", document.ID, "1", http.StatusConflict, apicode.ArtifactVersionDocument, nil},
			{"a deleted document's version", deletedDocument.ID, "1", http.StatusConflict, apicode.ArtifactVersionDocument, nil},
			{"a version the file does not have", file.ID, "3", http.StatusNotFound, apicode.VersionNotFound, nil},
			{"version 0", file.ID, "0", http.StatusBadRequest, apicode.InvalidVersion, nil},
			{"a version that is no number", file.ID, "first", http.StatusBadRequest, apicode.InvalidVersion, nil},
			{"a version past the column", file.ID, "2147483648", http.StatusBadRequest, apicode.InvalidVersion, nil},
		} {
			requireMarkWriteRefused(t, "delete "+refused.what+" at /api/"+version,
				dispatchRequest(t, handler, http.MethodDelete, versionPath(version, refused.id, refused.number), nil, "alice"),
				refused.status, refused.code.V1Name(), refused.words...)
		}
	}
	if after := fileVersionRows(t, database, file.ID); !equalVersionRows(after, before) {
		t.Fatalf("the refused deletes changed the file's versions: %+v, want %+v", after, before)
	}
	if removals := documentMarkEvents(t, database, "artifact.removed", file.ID); len(removals) != 0 {
		t.Fatalf("the refused deletes appended %+v, want nothing", removals)
	}

	requireDeleteAnswered(t, "delete version 1", dispatchRequest(t, handler, http.MethodDelete, versionPath("v1", file.ID, "1"), nil, "alice"))

	after := fileVersionRows(t, database, file.ID)
	if len(after) != 2 {
		t.Fatalf("the file holds %d versions after the delete of one, want its two rows: %+v", len(after), after)
	}
	requireTombstone(t, "version 1", before[0], after[0], "user", "alice")
	if !equalVersionRows(after[1:], before[1:]) || after[1].DeletedAt != nil {
		t.Fatalf("version 2 is %+v after the delete of version 1, want it as it was: %+v", after[1], before[1])
	}
	owed := owedRemovals(t, database)
	if removed, held := owed[files.SHA256(contents[0])]; !held || removed {
		t.Fatalf("the hash of version 1 is owed %t, removed %t, want it owed: %v", held, removed, owed)
	}
	if _, held := owed[files.SHA256(contents[1])]; held {
		t.Fatalf("the hash of version 2, which is live, is owed: %v", owed)
	}
	removals := documentMarkEvents(t, database, "artifact.removed", file.ID)
	if len(removals) != 1 || removals[0].IssueKey == nil || *removals[0].IssueKey != issue || removals[0].Actor.ID != "alice" {
		t.Fatalf("the artifact.removed events of the file are %+v, want one on %s's history by alice", removals, issue)
	}
	if payload := decodeRemoval(t, removals[0]); payload.Version == nil || *payload.Version != 1 ||
		string(payload.Artifact["id"]) != `"`+file.ID+`"` {
		t.Fatalf("the artifact.removed payload is %s, want the file and version 1", removals[0].Payload)
	}

	served := dispatchRequest(t, handler, http.MethodGet, versionPath("v1", file.ID, "2"), nil, "alice")
	if served.Code != http.StatusOK || served.Body.String() != string(contents[1]) {
		t.Fatalf("version 2 after the delete of version 1: status=%d body=%q, want 200 and its bytes", served.Code, served.Body.String())
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+file.ID, nil, "alice")
	artifact := decodeBody[model.Artifact](t, read)
	if read.Code != http.StatusOK || artifact.DeletedAt != nil || len(artifact.Versions) != 2 {
		t.Fatalf("the file after the delete of version 1: status=%d body=%s, want it live with both versions", read.Code, read.Body.String())
	}
	deleted, live := artifact.Versions[0], artifact.Versions[1]
	if deleted.DeletedAt == nil || deleted.DeletedBy == nil || deleted.DeletedBy.ID != "alice" || deleted.SHA256 != nil || deleted.Token != nil ||
		deleted.Size == nil || *deleted.Size != len(contents[0]) {
		t.Fatalf("version 1 reads %+v, want its mark by alice, its size, and no hash and no token", deleted)
	}
	if live.DeletedAt != nil || live.DeletedBy != nil || live.Token == nil {
		t.Fatalf("version 2 reads %+v, want it live with its token", live)
	}
	// A live version and a live file carry no mark at all, so their JSON is what it was before
	// versions were deleted.
	if named := strings.Count(read.Body.String(), `"deleted_at"`); named != 1 {
		t.Fatalf("the file's read names deleted_at %d times, want once, on version 1 alone: %s", named, read.Body.String())
	}
	if refusal := fileDeletedError(artifact); refusal != nil {
		t.Fatalf("fileDeletedError of the live file = %v, want none", refusal)
	}
	if refusal := fileVersionDeletedError(artifact, live); refusal != nil {
		t.Fatalf("fileVersionDeletedError of version 2 = %v, want none", refusal)
	}
	response := httptest.NewRecorder()
	(&server{}).writeHandlerError(response, httptest.NewRequest(http.MethodGet, versionPath("v1", file.ID, "1"), nil),
		fileVersionDeletedError(artifact, deleted))
	body := decodeBody[struct {
		Code      string      `json:"code"`
		DeletedAt time.Time   `json:"deleted_at"`
		DeletedBy model.Actor `json:"deleted_by"`
		Error     string      `json:"error"`
		Version   *int        `json:"version"`
	}](t, response)
	want := "Version 1 of rubric.txt was deleted by user alice at " + deleted.DeletedAt.UTC().Format(time.RFC3339) + "."
	if response.Code != http.StatusGone || body.Code != apicode.ArtifactDeleted.V1Name() || !body.DeletedAt.Equal(*deleted.DeletedAt) ||
		body.DeletedBy.ID != "alice" || body.Version == nil || *body.Version != 1 || body.Error != want ||
		response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the refusal of version 1 answered %d %s (Cache-Control %q), want 410 ARTIFACT_DELETED with the mark, version 1 and %q",
			response.Code, response.Body.String(), response.Header().Get("Cache-Control"), want)
	}

	for _, version := range []string{"v1", "v2"} {
		requireDeleteAnswered(t, "a second delete of version 1 at /api/"+version,
			dispatchRequest(t, handler, http.MethodDelete, versionPath(version, file.ID, "1"), nil, "alice"))
	}
	if again := fileVersionRows(t, database, file.ID); !equalVersionRows(again, after) {
		t.Fatalf("a second delete of version 1 changed the versions: %+v, want %+v", again, after)
	}
	if removals := documentMarkEvents(t, database, "artifact.removed", file.ID); len(removals) != 1 {
		t.Fatalf("the file holds %d artifact.removed events after the second deletes, want the first one", len(removals))
	}
}

// fileDeleteCase is one file a caller deletes: what it is, the owner path it is uploaded to, and
// the versions of the API its version's delete and its whole delete are sent at.
type fileDeleteCase struct {
	what, owner, versionAt, wholeAt string
}

// TestFileDeleteCallers: every writer of the file's project deletes a file and one version of it
// - the deployment's shared agent token naming its session, a broker token held to the file's
// project, and a person's own credential - of an open issue, of a closed issue and of the project
// itself, each tombstone recording that writer. A read-only token is refused 403 READ_ONLY_TOKEN,
// and a token held to another project 403 PROJECT_SCOPE for a private project's file and for a
// public project's files and images, an issue's and the project's own, by both deletes at both
// versions; a file of an agent's conversation, and its version, 400 ARTIFACT_AGENT_OWNED. Each
// refused file stays as it was: its versions, their hashes and their marks, no mark on its own
// row, no hash owed a removal and no artifact.removed; a public project's file still serves each
// version's bytes, and a person then deletes it. A token held to the file's project still deletes
// it once that project is private.
func TestFileDeleteCallers(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{files: filestest.NewMemory()})
	open := createInteractionIssue(t, rig.handler, brokerTestProject, "Files every writer deletes", "The spec.\n").Key
	closed := issueIn(t, rig.handler, brokerTestProject, "A closed issue's files")
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.broker.Says(sessionToken, liveNamedToken(caller.jkt))
	credentials := []deleteCredential{
		{
			name: "the shared agent token naming its session", kind: "session", id: sessionActor()["id"].(string),
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return sessionRequest(t, rig.handler, method, path, map[string]any{"actor": sessionActor()})
			},
		},
		{
			name: "a broker token held to the file's project", kind: "session", id: brokerTestSession,
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, method, path, sessionToken, nil))
			},
		},
		{
			name: "a person's own credential", kind: "user", id: "alice",
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, method, path, nil, "alice")
			},
		},
	}
	cases := []fileDeleteCase{
		{"a file of an open issue", "/api/v1/issues/" + open, "v1", "v2"},
		{"a file of a closed issue", "/api/v1/issues/" + closed, "v2", "v1"},
		{"a file of the project", "/api/v1/projects/" + brokerTestProject, "v1", "v2"},
	}
	uploaded := make([][]model.Artifact, len(credentials))
	for index := range credentials {
		for _, file := range cases {
			name := fmt.Sprintf("%s %d.txt", strings.ReplaceAll(file.what, " ", "-"), index)
			uploaded[index] = append(uploaded[index], uploadVersions(t, rig.handler, file.owner, name, "text/plain",
				[]byte("The first words of "+name+".\n"), []byte("The second words of "+name+".\n")))
		}
	}
	closeIssue(t, rig.handler, closed)

	for index, credential := range credentials {
		t.Run(credential.name, func(t *testing.T) {
			for position, file := range cases {
				artifact := uploaded[index][position]
				before := fileVersionRows(t, rig.database, artifact.ID)
				requireDeleteAnswered(t, "delete version 1 of "+file.what,
					credential.send(t, http.MethodDelete, "/api/"+file.versionAt+"/artifacts/"+artifact.ID+"/versions/1"))
				requireDeleteAnswered(t, "delete "+file.what,
					credential.send(t, http.MethodDelete, "/api/"+file.wholeAt+"/artifacts/"+artifact.ID))
				after := fileVersionRows(t, rig.database, artifact.ID)
				for number := range after {
					requireTombstone(t, fmt.Sprintf("version %d of %s", number+1, file.what), before[number], after[number],
						credential.kind, credential.id)
				}
				if removals := documentMarkEvents(t, rig.database, "artifact.removed", artifact.ID); len(removals) != 2 ||
					removals[0].Actor.ID != credential.id || removals[1].Actor.ID != credential.id {
					t.Fatalf("the artifact.removed events of %s are %+v, want two by %s %s", file.what, removals, credential.kind, credential.id)
				}
			}
		})
	}

	// requireUntouched fails unless the file's versions are as they were, its own row holds no
	// mark, no hash its versions hold is owed a removal, and it holds no artifact.removed.
	requireUntouched := func(t *testing.T, what string, file model.Artifact, before []fileVersionRow) {
		t.Helper()
		if after := fileVersionRows(t, rig.database, file.ID); !equalVersionRows(after, before) || after[len(after)-1].DeletedAt != nil {
			t.Fatalf("%s: the file's versions are %+v after the refusals, want them as they were: %+v", what, after, before)
		}
		requireLive(t, rig.database, file.ID)
		owed := owedRemovals(t, rig.database)
		for _, version := range before {
			if version.SHA256 == nil {
				t.Fatalf("%s: version %d holds no hash before the refusals: %+v", what, version.Number, before)
			}
			if _, held := owed[*version.SHA256]; held {
				t.Fatalf("%s: the refusals owe the removal of the hash of version %d: %v", what, version.Number, owed)
			}
		}
		if removals := documentMarkEvents(t, rig.database, "artifact.removed", file.ID); len(removals) != 0 {
			t.Fatalf("%s: the refusals appended %+v, want nothing", what, removals)
		}
	}
	deletes := func(id string) []struct{ method, path string } {
		return []struct{ method, path string }{
			{http.MethodDelete, "/api/v1/artifacts/" + id},
			{http.MethodDelete, "/api/v2/artifacts/" + id},
			{http.MethodDelete, "/api/v1/artifacts/" + id + "/versions/1"},
			{http.MethodDelete, "/api/v2/artifacts/" + id + "/versions/1"},
		}
	}

	t.Run("a read-only token", func(t *testing.T) {
		reader := newBrokerCaller(t)
		const readOnly = "a-read-only-token"
		rig.broker.Says(readOnly, readOnlyToken(reader.jkt))
		file := uploadVersions(t, rig.handler, "/api/v1/issues/"+open, "read-only.txt", "text/plain",
			[]byte("Kept.\n"), []byte("Kept again.\n"))
		before := fileVersionRows(t, rig.database, file.ID)
		for _, request := range deletes(file.ID) {
			requireMarkWriteRefused(t, request.method+" "+request.path+" with a read-only token",
				rig.serve(reader.presenting(t, request.method, request.path, readOnly, nil)),
				http.StatusForbidden, apicode.ReadOnlyToken.V1Name())
		}
		requireUntouched(t, "a read-only token", file, before)
	})

	t.Run("a token held to another project", func(t *testing.T) {
		private := createInteractionIssue(t, rig.handler, "PRV", "A private project's issue", "The spec.\n").Key
		file := uploadVersions(t, rig.handler, "/api/v1/issues/"+private, "private.txt", "text/plain",
			[]byte("Private.\n"), []byte("Private again.\n"))
		seedExec(t, rig.database, "the other project made private", `
			update projects set owner = 'alice', visibility = 'private' where key = 'PRV'
		`)
		before := fileVersionRows(t, rig.database, file.ID)
		for _, request := range deletes(file.ID) {
			requireMarkWriteRefused(t, request.method+" "+request.path+" with a token of "+brokerTestProject,
				rig.serve(caller.presenting(t, request.method, request.path, sessionToken, nil)),
				http.StatusForbidden, apicode.ProjectScope.V1Name())
		}
		requireUntouched(t, "a token held to another project", file, before)
	})

	t.Run("a token held to another project, at a public project's file and image", func(t *testing.T) {
		public := createInteractionIssue(t, rig.handler, "PUB", "A public project's issue", "The spec.\n").Key
		for _, row := range []struct {
			what, owner, name, contentType string
			contents                       [][]byte
		}{
			{"an issue's file", "/api/v1/issues/" + public, "public.txt", "text/plain",
				[][]byte{[]byte("Public.\n"), []byte("Public again.\n")}},
			{"the project's file", "/api/v1/projects/PUB", "public-project.txt", "text/plain",
				[][]byte{[]byte("The public project's.\n"), []byte("The public project's again.\n")}},
			{"an issue's image", "/api/v1/issues/" + public, "public-issue.png", "image/png",
				[][]byte{pngBytes("public issue pixels"), pngBytes("public issue pixels again")}},
			{"the project's image", "/api/v1/projects/PUB", "public.png", "image/png",
				[][]byte{pngBytes("public pixels"), pngBytes("public pixels again")}},
		} {
			file := uploadVersions(t, rig.handler, row.owner, row.name, row.contentType, row.contents...)
			before := fileVersionRows(t, rig.database, file.ID)
			for _, request := range deletes(file.ID) {
				requireMarkWriteRefused(t, request.method+" "+request.path+" of "+row.what+" of PUB with a token of "+brokerTestProject,
					rig.serve(caller.presenting(t, request.method, request.path, sessionToken, nil)),
					http.StatusForbidden, apicode.ProjectScope.V1Name())
			}
			requireUntouched(t, "a token held to another project, at "+row.what+" of PUB", file, before)
			for index, content := range row.contents {
				path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", file.ID, index+1)
				if served := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"); served.Code != http.StatusOK ||
					served.Body.String() != string(content) {
					t.Fatalf("GET %s after the refusals: status=%d body=%q, want 200 and its bytes", path, served.Code, served.Body.String())
				}
			}

			requireDeleteAnswered(t, "a person deletes version 1 of "+row.what+" of PUB",
				dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID+"/versions/1", nil, "alice"))
			requireDeleteAnswered(t, "a person deletes "+row.what+" of PUB",
				dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v2/artifacts/"+file.ID, nil, "alice"))
			after := fileVersionRows(t, rig.database, file.ID)
			if len(after) != len(before) {
				t.Fatalf("%s of PUB after a person's deletes: %+v, want its %d versions kept", row.what, after, len(before))
			}
			for number := range after {
				requireTombstone(t, fmt.Sprintf("version %d of %s", number+1, row.name), before[number], after[number], "user", "alice")
			}
		}
	})

	t.Run("a file of an agent's conversation", func(t *testing.T) {
		file := uploadVersions(t, rig.handler, "/api/v1/agents/session-file-deletes", "report.txt", "text/plain",
			[]byte("A report.\n"), []byte("A report, again.\n"))
		before := fileVersionRows(t, rig.database, file.ID)
		for _, request := range deletes(file.ID) {
			requireMarkWriteRefused(t, request.method+" "+request.path+" of a conversation's file",
				dispatchRequest(t, rig.handler, request.method, request.path, nil, "alice"),
				http.StatusBadRequest, apicode.ArtifactAgentOwned.V1Name(), "conversation")
		}
		requireUntouched(t, "a file of an agent's conversation", file, before)
	})

	// Last, since it makes the project of every case above private.
	t.Run("a token held to the file's project, once that project is private", func(t *testing.T) {
		files := []model.Artifact{
			uploadVersions(t, rig.handler, "/api/v1/issues/"+open, "own-private.txt", "text/plain",
				[]byte("Ours.\n"), []byte("Ours again.\n")),
			uploadVersions(t, rig.handler, "/api/v1/projects/"+brokerTestProject, "own-private-project.txt", "text/plain",
				[]byte("The project's own.\n"), []byte("The project's own, again.\n")),
		}
		seedExec(t, rig.database, "the token's project made private", `
			update projects set owner = 'alice', visibility = 'private' where key = $1
		`, brokerTestProject)
		for _, file := range files {
			before := fileVersionRows(t, rig.database, file.ID)
			requireDeleteAnswered(t, "delete version 1 of "+file.Name+" of the private "+brokerTestProject,
				rig.serve(caller.presenting(t, http.MethodDelete, "/api/v2/artifacts/"+file.ID+"/versions/1", sessionToken, nil)))
			requireDeleteAnswered(t, "delete "+file.Name+" of the private "+brokerTestProject,
				rig.serve(caller.presenting(t, http.MethodDelete, "/api/v1/artifacts/"+file.ID, sessionToken, nil)))
			after := fileVersionRows(t, rig.database, file.ID)
			if len(after) != len(before) {
				t.Fatalf("%s after its deletes: %+v, want its %d versions kept", file.Name, after, len(before))
			}
			for number := range after {
				requireTombstone(t, fmt.Sprintf("version %d of %s", number+1, file.Name), before[number], after[number],
					"session", brokerTestSession)
			}
			if removals := documentMarkEvents(t, rig.database, "artifact.removed", file.ID); len(removals) != 2 ||
				removals[0].Actor.ID != brokerTestSession || removals[1].Actor.ID != brokerTestSession {
				t.Fatalf("the artifact.removed events of %s are %+v, want two by session %s", file.Name, removals, brokerTestSession)
			}
		}
	})
}

// seedRoleFile stores, by SQL through the test store, issueKey's file at the slug of its
// Verification document, as an upload of a file under verification.md stored it before such an
// upload was refused (apitest.SeedRoleDocumentAsFile), with versions versions, each holding its
// bytes and their hash, and answers its id.
func seedRoleFile(t *testing.T, database *store.Store, issueKey string, versions int) string {
	t.Helper()
	id := apitest.SeedRoleDocumentAsFile(t, database.Pool, issueKey, "verification.md", "file", "text/plain",
		[]byte("Version 1 of a Verification document stored as a file.\n"))
	for number := 2; number <= versions; number++ {
		content := fmt.Appendf(nil, "Version %d of a Verification document stored as a file.\n", number)
		seedExec(t, database, fmt.Sprintf("verification.md's version %d", number), `
			insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			values ($1, $2, $3, 'text/plain', $4, $5, '[{"kind":"user","id":"alice"}]')`,
			id, number, content, len(content), files.SHA256(content))
	}
	return id
}

// TestFileDeleteOfARoleFileTakesASession: a file an issue holds at the slug of its Verification
// document, stored before an upload of a file under a role's name was refused, is deleted as any
// other file of the issue is, by any writer the delete takes: an agent's session, which is no
// person, deletes one version of it at /api/v1 and then the whole file at /api/v2, each tombstone
// recording that session.
func TestFileDeleteOfARoleFileTakesASession(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "ROLEF", "A Verification document stored as a file", "The spec.\n").Key
	id := seedRoleFile(t, database, issue, 2)
	before := fileVersionRows(t, database, id)
	acting := map[string]any{"actor": sessionActor()}

	requireDeleteAnswered(t, "a session's delete of version 1 of the file",
		sessionRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+id+"/versions/1", acting))
	requireDeleteAnswered(t, "a session's delete of the whole file",
		sessionRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+id, acting))
	after := fileVersionRows(t, database, id)
	if len(after) != len(before) {
		t.Fatalf("the file holds the versions %+v after the session's deletes, want the %d it held", after, len(before))
	}
	for number := range after {
		requireTombstone(t, fmt.Sprintf("version %d of the file", number+1), before[number], after[number], "session", "session-0123456789abcdef")
	}
}

// TestFileDeleteOwesWithNoBucket: a deployment whose processes have no file store still owes the
// removal of each hash a delete clears, and deletes no object: `backfill-files --restore` puts the
// bytes back into the rows and leaves the objects in the bucket, so a bucket the deployment no
// longer names can hold them. A removal pass with a store, started after, removes the object of
// each owed hash that no live version holds, and leaves the object of a hash another file's live
// version holds, whose owed row it deletes.
func TestFileDeleteOwesWithNoBucket(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "NOBKT", "A file deleted with no bucket", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	alone, shared := []byte("Bytes no other file holds.\n"), []byte("Bytes another file holds too.\n")
	file := uploadVersions(t, handler, owner, "log.txt", "text/plain", alone, shared)
	uploadVersions(t, handler, owner, "copy.txt", "text/plain", shared)
	for _, version := range fileVersionRows(t, database, file.ID) {
		if !version.Bytes {
			t.Fatalf("version %d of a file uploaded with no store holds no bytes in its row", version.Number)
		}
	}
	// The bucket the restore left the objects in, which no process of this deployment names.
	bucket := filestest.NewMemory()
	for _, content := range [][]byte{alone, shared} {
		if err := bucket.Put(ctx, files.SHA256(content), "text/plain", content); err != nil {
			t.Fatalf("put an object the restore left: %v", err)
		}
	}

	requireDeleteAnswered(t, "delete the file", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+file.ID, nil, "alice"))

	want := map[string]bool{files.SHA256(alone): false, files.SHA256(shared): false}
	if owed := owedRemovals(t, database); !maps.Equal(owed, want) {
		t.Fatalf("the removals owed after the delete are %v, want both hashes owed: %v", owed, want)
	}
	if bucket.Len() != 2 {
		t.Fatalf("the bucket holds %d objects after the delete, want the two it held: the delete deletes no object", bucket.Len())
	}

	pass := files.RemovalPass{DB: database.Pool, Store: bucket, EarlierBuild: earlierFileRemoval}
	pass.Pass(ctx)

	if _, err := bucket.Get(ctx, files.SHA256(alone)); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("the object no live version holds reads %v after the pass, want it removed", err)
	}
	object, err := bucket.Get(ctx, files.SHA256(shared))
	if err != nil {
		t.Fatalf("the object another file's live version holds reads %v after the pass, want it kept", err)
	}
	_ = object.Body.Close()
	if owed := owedRemovals(t, database); !maps.Equal(owed, map[string]bool{files.SHA256(alone): true}) {
		t.Fatalf("the removals after the pass are %v, want the removed hash marked removed and the held one's row gone", owed)
	}
}

// TestFileDeletePicture: a picture of an issue, uploaded with no file store, is deleted: its row
// stays, its one version becomes a tombstone, its hash is owed, and the issue's history holds one
// artifact.removed naming it.
func TestFileDeletePicture(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "PICT", "A picture deleted", "The spec.\n").Key
	picture := uploadImage(t, handler, issue, "diagram.png", "pixels").Artifact
	before := fileVersionRows(t, database, picture.ID)

	requireDeleteAnswered(t, "delete the picture", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+picture.ID, nil, "alice"))

	after := fileVersionRows(t, database, picture.ID)
	if len(before) != 1 || len(after) != 1 {
		t.Fatalf("the picture holds %d versions before its delete and %d after, want its one row kept", len(before), len(after))
	}
	requireTombstone(t, "the picture's version", before[0], after[0], "user", "alice")
	if owed := owedRemovals(t, database); !maps.Equal(owed, map[string]bool{files.SHA256(pngBytes("pixels")): false}) {
		t.Fatalf("the removals owed after the delete are %v, want the picture's hash owed", owed)
	}
	read, err := loadArtifactRowByID(context.Background(), database.Pool, picture.ID)
	if err != nil || read.Kind != "image" || read.DeletedAt == nil {
		t.Fatalf("the picture's row reads %+v (%v), want it kept, marked deleted by its version", read, err)
	}
	removals := documentMarkEvents(t, database, "artifact.removed", picture.ID)
	if len(removals) != 1 || removals[0].IssueKey == nil || *removals[0].IssueKey != issue {
		t.Fatalf("the artifact.removed events of the picture are %+v, want one on %s's history", removals, issue)
	}
}

// TestFileDeleteKeepsWhatLinks: the delete of an image changes no text and no record that links
// to it: a comment, an ask and a message that name it, a document that shows it, the approved
// version of that document, and a check result whose screenshot it is all read the same after
// the delete as before, through their routes and in their rows, and the links to it stay.
func TestFileDeleteKeepsWhatLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createInteractionIssue(t, handler, "LINKS", "An image many things name", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	image := uploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
	ref := "dispatch://" + issue.Key + "/artifact/" + image.Slug
	comment := postedID(t, handler, owner+"/comments", map[string]any{"body": "The diagram is at " + ref + "."})
	ask := postedID(t, handler, owner+"/asks", map[string]any{"question": "Is " + ref + " the diagram we keep?"})
	message := postedID(t, handler, owner+"/messages", map[string]any{"body": "See " + ref + " before the review."})
	document := uploadDocument(t, handler, owner, "design.md", "# Design\n\n![The diagram]("+ref+")\n").Artifact
	seedExec(t, database, "the approval of the document's version", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, 1, 'approved', '{"kind":"user","id":"alice"}')
	`, document.ID)
	var result string
	if err := database.Pool.QueryRow(ctx, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
		                           check_sha256, role, commit_sha, verdict, actor, screenshots)
		values ($1, $1, $2::uuid, 'c-picture', 1, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
		        '{"kind":"user","id":"alice"}', array[$3])
		returning id::text
	`, issue.Key, issue.PrimaryArtifactID, ref).Scan(&result); err != nil {
		t.Fatalf("record a check result whose screenshot is the image: %v", err)
	}
	awaitLinked(t, handler, ref, comment)
	awaitLinked(t, handler, ref, document.ID)

	// read is what each linking item answers and holds: its text through its route, and its
	// row, the document's versions and their approval, the check result's screenshots, the links
	// to the image, through the database, and the edges the reference read gives the image.
	read := func() map[string]string {
		t.Helper()
		answers := map[string]string{}
		// Each item read answers its item under a member of its own (wrapper), and a version read
		// answers the version itself.
		for _, route := range []struct{ what, path, wrapper, member string }{
			{"the comment", "/api/v1/comments/" + comment, "comment", "body"},
			{"the ask", "/api/v1/asks/" + ask, "ask", "question"},
			{"the message", "/api/v1/messages/" + message, "message", "body"},
			{"the document's approved version", "/api/v1/artifacts/" + document.ID + "/versions/1", "", "markdown"},
		} {
			response := dispatchRequest(t, handler, http.MethodGet, route.path, nil, "alice")
			item := response.Body.Bytes()
			var answer map[string]json.RawMessage
			err := json.Unmarshal(item, &answer)
			if err == nil && route.wrapper != "" {
				item = answer[route.wrapper]
				answer = nil
				err = json.Unmarshal(item, &answer)
			}
			if response.Code != http.StatusOK || err != nil || answer[route.member] == nil {
				t.Fatalf("read %s: status=%d body=%s, want 200 with its %s", route.what, response.Code, response.Body.String(), route.member)
			}
			answers[route.what] = string(answer[route.member])
		}
		for _, row := range []struct{ what, query, arg string }{
			{"the comment's row", `select body from comments where id::text = $1`, comment},
			{"the ask's row", `select question from asks where id::text = $1`, ask},
			{"the message's row", `select body from messages where id::text = $1`, message},
			{"the document's versions", `select string_agg(number || ':' || markdown, '|' order by number) from artifact_versions where artifact_id::text = $1`, document.ID},
			{"the document's approval", `select string_agg(version || ':' || state, '|' order by version) from artifact_reviews where artifact_id::text = $1`, document.ID},
			{"the check result's screenshots", `select array_to_string(screenshots, '|') from check_results where id::text = $1`, result},
			{"the links to the image", `select count(*)::text from block_refs where to_kind = 'artifact' and to_id = $1`, image.RefKey},
		} {
			var value *string
			if err := database.Pool.QueryRow(ctx, row.query, row.arg).Scan(&value); err != nil || value == nil {
				t.Fatalf("read %s: %v (%v)", row.what, value, err)
			}
			answers[row.what] = *value
		}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(ref), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the references to the image: status=%d body=%s", response.Code, response.Body.String())
		}
		var edges []string
		for _, edge := range decodeBody[model.GraphReferences](t, response).Edges {
			edges = append(edges, edge.Kind+" "+edge.Direction+" "+edge.Node.Kind+" "+edge.Node.ID)
		}
		slices.Sort(edges)
		answers["the references to the image"] = strings.Join(edges, "|")
		return answers
	}
	before := read()
	if before["the references to the image"] == "" || !strings.Contains(before["the check result's screenshots"], ref) {
		t.Fatalf("before the delete nothing links to the image, so the census proves nothing: %v", before)
	}

	requireDeleteAnswered(t, "delete the image", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+image.ID, nil, "alice"))
	if after := fileVersionRows(t, database, image.ID); len(after) != 1 || after[0].DeletedAt == nil {
		t.Fatalf("the image's versions after the delete are %+v, want its one version deleted", after)
	}

	if after := read(); !maps.Equal(before, after) {
		t.Fatalf("the delete changed what links to the image: before %v, after %v", before, after)
	}
}
