package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const placedSession, absentSession = "session-of-a-private-project", "session-that-nobody-has"

func newConversationPlacementRig(t *testing.T) *privateProjectRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "alice", "full", "")
	seedMember(t, rig.database, rig.deps, "carol", "full", "")
	seedExec(t, rig.database, "a private project's session", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, placedSession, privateTestProject)
	rig.makePrivate(t)
	return rig
}

func uploadToConversation(t *testing.T, rig *privateProjectRig, version, session, person, name, words string) (string, string) {
	t.Helper()
	response := multipartRequest(t, rig.handler, "/api/"+version+"/agents/"+session+"/artifacts",
		map[string]string{"name": name}, name, "text/plain", []byte(words), person)
	requireTaken(t, person+" uploads "+name+" to "+session+" at "+version, response, http.StatusCreated)
	file := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, response)
	return file.Artifact.ID, response.Body.String()
}

type storedPlacement struct {
	File, Version *string
	Parties       []string
	Origin        string
}

func requirePlacement(t *testing.T, rig *privateProjectRig, file, project string, parties []string, origin string) {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select a.subject_project as file, v.project_key as version, coalesce(v.parties, '{}') as parties, v.writer_origin as origin
		from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1 where a.id = $1`, file)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[storedPlacement])
	if err != nil {
		t.Fatal(err)
	}
	if deref(got.File) != project || deref(got.Version) != project || !slices.Equal(got.Parties, parties) || got.Origin != origin {
		t.Errorf("the file is stored under project %q, its version under %q for %v by %q; want %q for %v by %q",
			deref(got.File), deref(got.Version), got.Parties, got.Origin, project, parties, origin)
	}
}

func requireFileReads(t *testing.T, rig *privateProjectRig, viewer store.Viewer, file string, want bool) {
	t.Helper()
	for table, column := range map[string]string{"artifacts": "id", "artifact_versions": "artifact_id"} {
		var role string
		var reads bool
		if err := rig.served.deps.Store.Pool.QueryRow(store.WithViewer(t.Context(), viewer),
			`select current_user::text, exists (select from public.`+table+` where `+column+` = $1)`, file).Scan(&role, &reads); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || reads != want {
			t.Errorf("%s as %s reads %s of the file: %t, want %t", viewer.Person, role, table, reads, want)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/artifacts/"+file+"/versions/1", nil, viewer.Person)
		if status := map[bool]int{true: http.StatusOK, false: http.StatusNotFound}[want]; read.Code != status {
			t.Errorf("%s reads the file at %s: %d %s, want %d", viewer.Person, version, read.Code, read.Body, status)
		}
	}
}

func conversationFiles(t *testing.T, rig *privateProjectRig, session, person string) (int, []string) {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/"+session+"/artifacts", nil, person)
	if response.Code != http.StatusOK {
		return response.Code, nil
	}
	var ids []string
	for _, file := range decodeBody[[]model.Artifact](t, response) {
		ids = append(ids, file.ID)
	}
	return response.Code, ids
}

func TestAFileOfAMemberToAHiddenConversationKeepsItsProject(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	member := store.Viewer{Person: "alice", Open: true, Sees: []string{brokerTestProject, privateTestProject}}
	outsider := store.Viewer{Person: "carol", Open: true, Sees: []string{brokerTestProject}}
	for _, version := range []string{"v1", "v2"} {
		file, _ := uploadToConversation(t, rig, version, placedSession, "alice", version+"-plan.txt", "Words of the private project.")
		requirePlacement(t, rig, file, privateTestProject, []string{}, "conversation")
		requireFileReads(t, rig, member, file, true)
		requireFileReads(t, rig, outsider, file, false)

		seedExec(t, rig.database, "a later write of the same version by the server", `update artifact_versions set summary = 'read again' where artifact_id = $1`, file)
		requirePlacement(t, rig, file, privateTestProject, []string{}, "conversation")
	}
}

func TestAFileToAHiddenConversationStaysItsWritersOwn(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	for _, version := range []string{"v1", "v2"} {
		name, words := version+"-notes.txt", "Words of an outsider."
		if version == "v1" {
			uploadToConversation(t, rig, version, placedSession, "alice", name, "A file that takes the plain address.")
		}
		hidden, hiddenAnswer := uploadToConversation(t, rig, version, placedSession, "carol", name, words)
		missing, missingAnswer := uploadToConversation(t, rig, version, absentSession, "carol", name, words)
		requirePlacement(t, rig, hidden, "", []string{"person:carol"}, store.UnseenSessionOrigin)
		requirePlacement(t, rig, missing, "", []string{"person:carol"}, "owner")
		if got, want := conversationAnswer(t, hiddenAnswer, hidden, placedSession), conversationAnswer(t, missingAnswer, missing, absentSession); got != want {
			t.Errorf("the hidden conversation answers %s\nand the missing one %s", got, want)
		}
		hiddenStatus, hiddenList := conversationFiles(t, rig, placedSession, "carol")
		missingStatus, missingList := conversationFiles(t, rig, absentSession, "carol")
		if hiddenStatus != missingStatus || slices.Contains(hiddenList, hidden) != slices.Contains(missingList, missing) || len(hiddenList) != len(missingList) {
			t.Errorf("carol lists the hidden conversation as %d %v and the missing one as %d %v", hiddenStatus, hiddenList, missingStatus, missingList)
		}
		if status, listed := conversationFiles(t, rig, placedSession, "alice"); status != http.StatusOK || slices.Contains(listed, hidden) {
			t.Errorf("the session's reader lists %d %v, which must leave out the outsider's file %s", status, listed, hidden)
		}
	}
	seedMember(t, rig.database, rig.deps, "carol", "full", privateTestProject)
	seedExec(t, rig.database, "a later write of the outsider's versions", `update artifact_versions set summary = 'read again' where writer_origin = $1`, store.UnseenSessionOrigin)
	if placed := countRows(t, rig.database, `select count(*) from artifact_versions where writer_origin = $1 and project_key is not null`, store.UnseenSessionOrigin); placed != 0 {
		t.Errorf("%d versions moved into the session's project once their writer could see it", placed)
	}
}

func TestASessionsReaderDoesNotWriteAVersionOfAnOutsidersFile(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	for _, version := range []string{"v1", "v2"} {
		name := version + "-same.txt"
		outsiders, _ := uploadToConversation(t, rig, version, placedSession, "carol", name, "Words of an outsider.")
		readers, _ := uploadToConversation(t, rig, version, placedSession, "alice", name, "Words of the private project.")
		if readers == outsiders {
			t.Fatalf("the session's reader wrote a version of the outsider's file %s", outsiders)
		}
		requirePlacement(t, rig, readers, privateTestProject, []string{}, "conversation")
		requirePlacement(t, rig, outsiders, "", []string{"person:carol"}, store.UnseenSessionOrigin)
		if status, listed := conversationFiles(t, rig, placedSession, "alice"); status != http.StatusOK || !slices.Contains(listed, readers) || slices.Contains(listed, outsiders) {
			t.Errorf("the session's reader lists %d %v, want %s without %s", status, listed, readers, outsiders)
		}
		again, _ := uploadToConversation(t, rig, version, placedSession, "carol", name, "The outsider's next words.")
		if again != outsiders {
			t.Errorf("the outsider's second upload went to the file %s, want a version of their own %s", again, outsiders)
		}
	}
}

func TestAnEarlierBuildsFileToAConversationTakesItsProject(t *testing.T) {
	t.Parallel()
	rig := newConversationPlacementRig(t)
	const file = "6f000000-0000-4000-8000-000000000001"
	seedExec(t, rig.database, "a file that a build without a viewer stores", `with stored as (
			insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1, $2, 'old-txt', 'old.txt', 'file', '{"kind":"user","id":"carol"}') returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, '\x61', 'text/plain', 1, repeat('a', 64), '[{"kind":"user","id":"carol"}]' from stored`, file, placedSession)
	requirePlacement(t, rig, file, privateTestProject, []string{}, "conversation")
}

func conversationAnswer(t *testing.T, answer, file, session string) string {
	t.Helper()
	answer = strings.ReplaceAll(strings.ReplaceAll(answer, file, "FILE"), session, "SESSION")
	answer = strings.ReplaceAll(answer, "-"+file[:8], "-ID")
	return readerUUIDPattern.ReplaceAllString(readerTimePattern.ReplaceAllString(answer, "TIME"), "ID")
}
