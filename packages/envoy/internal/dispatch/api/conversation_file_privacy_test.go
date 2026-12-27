package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func uploadConversationFile(t *testing.T, rig *privateProjectRig, login, name, content string) artifactUploadResponse {
	t.Helper()
	response := multipartRequest(t, rig.handler, "/api/v1/agents/"+agentSession+"/artifacts",
		map[string]string{"name": name}, name, "text/plain", []byte(content), login)
	requireTaken(t, "upload "+name+" as "+login, response, http.StatusCreated)
	return decodeBody[artifactUploadResponse](t, response)
}

func requireConversationVersions(t *testing.T, rig *privateProjectRig, artifactID, person string, want []int) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: person})
	var role string
	if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("raw version reader: role=%q error=%v, want %s", role, err, store.RequestRole)
	}
	rows, err := rig.served.deps.Store.Pool.Query(ctx, `select number from artifact_versions where artifact_id = $1 order by number`, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%s's raw versions = %v, error=%v, want %v", person, got, err, want)
	}
}

func TestEachVersionOfAConversationFileIsItsWritersOwn(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	first := uploadConversationFile(t, rig, "alice", "notes.txt", "Alice's original words.")
	second := uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's replacement words.")
	for _, row := range []struct {
		statement string
		want      []string
	}{
		{`select parties from artifact_versions where artifact_id = $1 and number = 1`, []string{"person:alice"}},
		{`select parties from artifact_versions where artifact_id = $1 and number = 2`, []string{"person:bob"}},
		{`select parties from artifacts where id = $1`, []string{"person:bob"}},
		{`select parties from artifact_version_counts where artifact_id = $1`, []string{"person:bob"}},
	} {
		var parties []string
		if err := rig.database.Pool.QueryRow(t.Context(), row.statement, first.Artifact.ID).Scan(&parties); err != nil || !slices.Equal(parties, row.want) {
			t.Fatalf("stored parties = %v, error=%v, want %v for %s", parties, err, row.want, row.statement)
		}
	}
	if second.Artifact.ID != first.Artifact.ID || second.Version.Number != 2 {
		t.Fatalf("replacement = %+v, want version 2 of %s", second, first.Artifact.ID)
	}
	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	for _, base := range []string{
		"/api/v1/agents/" + agentSession + "/artifacts/" + first.Artifact.Slug,
		"/api/v1/artifacts/" + first.Artifact.ID,
		"/api/v2/artifacts/" + first.Artifact.ID,
	} {
		for _, read := range []struct {
			person, content string
			number          int
		}{
			{"alice", "Alice's original words.", 1},
			{"bob", "Bob's replacement words.", 2},
		} {
			path := base + "/versions/" + strconv.Itoa(read.number)
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, read.person)
			if response.Code != http.StatusOK || response.Body.String() != read.content {
				t.Fatalf("%s reads %s: %d %s", read.person, path, response.Code, response.Body.String())
			}
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, base+"/versions/"+strconv.Itoa(3-read.number), nil, read.person)
			if hidden.Code != http.StatusNotFound {
				t.Errorf("%s reads the other writer at %s: %d %s", read.person, base, hidden.Code, hidden.Body.String())
			}
		}
	}
	current := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/artifacts/"+first.Artifact.ID, nil, "alice")
	requireTaken(t, "Alice reads the current file owned by Bob", current, http.StatusNotFound)
	older := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts/"+first.Artifact.ID+"/versions", nil, "alice")
	requireTaken(t, "Alice lists her historical version", older, http.StatusOK)
	olderPage := decodeBody[page[model.Version]](t, older)
	if olderPage.Total != 1 || len(olderPage.Items) != 1 || olderPage.Items[0].Number != 1 {
		t.Errorf("Alice's version page = %+v, want only her version 1", olderPage)
	}
	listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts/"+first.Artifact.ID+"/versions", nil, "bob")
	requireTaken(t, "Bob lists his versions", listed, http.StatusOK)
	page := decodeBody[struct {
		Items []model.Version `json:"items"`
		Total int             `json:"total"`
	}](t, listed)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Number != 2 {
		t.Errorf("Bob's version page = %+v, want only his version 2 and total 1", page)
	}
	requireConversationVersions(t, rig, first.Artifact.ID, "alice", []int{1})
	requireConversationVersions(t, rig, first.Artifact.ID, "bob", []int{2})
	for _, person := range []string{"alice", "bob"} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person})
		var current bool
		if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select exists(select 1 from artifact_version_counts where artifact_id = $1)`,
			first.Artifact.ID).Scan(&current); err != nil || current != (person == "bob") {
			t.Fatalf("%s reads the current count projection: visible=%t error=%v", person, current, err)
		}
	}
}

// A person's agent token that is held to a project proves no session, so it can write to
// the file of any conversation, and the file's key follows it from project to project. A
// second foreign key that held the copied key to the file's would refuse such a write:
// PostgreSQL checks it before the file's trigger passes the key on.
func TestTheKeyOfAConversationFileFollowsItsLastWriter(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "keys to issues alone", true: "control: a second key to the file"}[control], func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
			if control {
				seedExec(t, rig.database, "a unique key over the file and its project",
					`alter table artifacts add constraint artifacts_id_subject_project_unique unique (id, subject_project)`)
				seedExec(t, rig.database, "a second foreign key to the file", `alter table artifact_version_counts add constraint artifact_version_counts_artifact_row_security_fkey
					foreign key (artifact_id, project_key) references artifacts (id, subject_project) on delete cascade`)
			}
			write := func(project string, number int) *httptest.ResponseRecorder {
				minted := rig.asPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
					"name": "the writer of version " + strconv.Itoa(number), "scopes": []string{model.ScopePerson}, "projects": []string{project},
				})
				requireTaken(t, "mint a token held to "+project, minted, http.StatusCreated)
				body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("Version "+strconv.Itoa(number)))
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentSession+"/artifacts", body)
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("Authorization", "Bearer "+decodeBody[agentTokenResponse](t, minted).Token)
				return rig.serve(request)
			}
			var file string
			for index, project := range []string{brokerTestProject, privateTestProject} {
				answer := write(project, index+1)
				if control && index == 1 {
					if answer.Code != http.StatusInternalServerError {
						t.Errorf("control: the write of another project's token answers %d %s, want the second foreign key to refuse it", answer.Code, answer.Body)
					}
					return
				}
				requireTaken(t, "a token held to "+project+" writes to the file", answer, http.StatusCreated)
				written := decodeBody[artifactUploadResponse](t, answer)
				if index == 0 {
					file = written.Artifact.ID
				}
				if written.Artifact.ID != file || written.Version.Number != index+1 {
					t.Fatalf("the token held to %s wrote version %d of %s, want version %d of %s", project, written.Version.Number, written.Artifact.ID, index+1, file)
				}
				var held, copied string
				if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(a.subject_project, 'none'), coalesce(c.project_key, 'none')
					from artifacts a join artifact_version_counts c on c.artifact_id = a.id where a.id = $1`, file).Scan(&held, &copied); err != nil {
					t.Fatal(err)
				}
				if held != project || copied != project {
					t.Errorf("after the write of %s's token the file is in %s and its count in %s, want both there", project, held, copied)
				}
			}
		})
	}
}

func TestALimitedMemberCannotTakeAColleaguesTextByWritingToTheFile(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	first := uploadConversationFile(t, rig, "alice", "notes.txt", "Alice's private original.")
	uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's own text.")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	third := uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's next text.")
	if third.Artifact.ID != first.Artifact.ID || third.Version.Number != 3 {
		t.Fatalf("limited replacement = %+v, want version 3 of %s", third, first.Artifact.ID)
	}
	for _, version := range []string{"v1", "v2"} {
		base := "/api/" + version + "/artifacts/" + first.Artifact.ID
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, base+"/versions/1", nil, "bob")
		missing := dispatchRequest(t, rig.handler, http.MethodGet, base+"/versions/99", nil, "bob")
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code ||
			strings.ReplaceAll(hidden.Body.String(), "version 1", "version 99") != missing.Body.String() {
			t.Errorf("%s hidden version: %d %s; missing: %d %s", version, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		own := dispatchRequest(t, rig.handler, http.MethodGet, base+"/versions/3", nil, "bob")
		if own.Code != http.StatusOK || own.Body.String() != "Bob's next text." {
			t.Errorf("%s replacement reads %d %s", version, own.Code, own.Body.String())
		}
	}
	requireConversationVersions(t, rig, first.Artifact.ID, "bob", []int{2, 3})
	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	requireConversationVersions(t, rig, first.Artifact.ID, "alice", []int{1})
	for _, version := range []string{"v1", "v2"} {
		for _, body := range []string{`{"summary":"Take the file."}`, `{"summary":""}`, `{`} {
			answer := func(id, key string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/artifacts/"+id+"/versions", strings.NewReader(body))
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Idempotency-Key", key)
				return rig.serve(request)
			}
			key := "hidden-" + version + strconv.Itoa(len(body))
			hidden := answer(first.Artifact.ID, key)
			replayed := answer(first.Artifact.ID, key)
			missing := answer(missingDocument, "missing-"+version+strconv.Itoa(len(body)))
			if hidden.Code != missing.Code || !bytes.Equal(hidden.Body.Bytes(), missing.Body.Bytes()) ||
				replayed.Code != hidden.Code || !bytes.Equal(replayed.Body.Bytes(), hidden.Body.Bytes()) ||
				(strings.Contains(body, "Take") && hidden.Code != http.StatusNotFound) {
				t.Errorf("%s body %q: hidden %d %s; replay %d %s; missing %d %s", version, body,
					hidden.Code, hidden.Body.String(), replayed.Code, replayed.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
}

func TestAnUploadUnderAHiddenFilesNameMakesTheCallersOwnFile(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	first := uploadConversationFile(t, rig, "alice", "notes.txt", "Alice's hidden file.")
	firstV2 := uploadConversationFile(t, rig, "alice", "report.txt", "Alice's hidden v2-name file.")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	second := uploadConversationFile(t, rig, "bob", "notes.txt", "Bob's independent file.")
	if second.Artifact.ID == first.Artifact.ID || second.Artifact.Slug != "notes-txt-2" || second.Version.Number != 1 || len(second.Artifact.Versions) != 1 {
		t.Fatalf("same-name upload = %+v, want a new file notes-txt-2 with its own first version", second)
	}
	body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("Bob's v2 independent file."))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v2/agents/"+agentSession+"/artifacts", body)
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("X-Dispatch-User", "bob")
	request.Header.Set("Idempotency-Key", "hidden-name-v2")
	v2Upload := rig.serve(request)
	requireTaken(t, "v2 upload under a hidden file's name", v2Upload, http.StatusCreated)
	v2File := decodeBody[artifactUploadV2](t, v2Upload)
	if v2File.Artifact.ID == firstV2.Artifact.ID || v2File.Artifact.Slug != "report-txt-2" || v2File.Version.Number != 1 ||
		v2File.Artifact.VersionCount != 1 {
		t.Fatalf("v2 hidden-name upload = %+v, want report-txt-2 with only its own first version", v2File)
	}
	readV2 := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts/"+v2File.Artifact.ID+"/versions/1", nil, "bob")
	if readV2.Code != http.StatusOK || readV2.Body.String() != "Bob's v2 independent file." {
		t.Fatalf("read v2-uploaded file: %d %s", readV2.Code, readV2.Body.String())
	}
	hiddenV2 := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts/"+firstV2.Artifact.ID+"/versions/1", nil, "bob")
	requireTaken(t, "v2 upload discloses none of the earlier file", hiddenV2, http.StatusNotFound)
	for _, version := range []string{"v1", "v2"} {
		base := "/api/" + version + "/artifacts/"
		for _, suffix := range []string{"", "/versions/1"} {
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, base+first.Artifact.ID+suffix, nil, "bob")
			requireTaken(t, "Bob reads Alice's hidden file", hidden, http.StatusNotFound)
		}
		own := dispatchRequest(t, rig.handler, http.MethodGet, base+second.Artifact.ID+"/versions/1", nil, "bob")
		if own.Code != http.StatusOK || own.Body.String() != "Bob's independent file." {
			t.Errorf("%s own file reads %d %s", version, own.Code, own.Body.String())
		}
		original := dispatchRequest(t, rig.handler, http.MethodGet, base+first.Artifact.ID+"/versions/1", nil, "alice")
		if original.Code != http.StatusOK || original.Body.String() != "Alice's hidden file." {
			t.Errorf("%s original file reads %d %s", version, original.Code, original.Body.String())
		}
	}
	requireConversationVersions(t, rig, first.Artifact.ID, "bob", nil)
	requireConversationVersions(t, rig, second.Artifact.ID, "bob", []int{1})
}
