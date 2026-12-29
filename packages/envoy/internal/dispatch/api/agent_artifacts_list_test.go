package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	listedSession = "s-listed-files"
	listedFile    = "photo.png"
)

func listedFilesPath(session string) string {
	return "/api/v1/agents/" + session + "/artifacts"
}

func seedListedFile(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', $2, 'image', '{"kind":"user","id":"alice"}')
	`, listedSession, listedFile); err != nil {
		t.Fatalf("write the conversation's file: %v", err)
	}
}

func TestAnAgentsConversationListsItsFilesNewestFirst(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	const other = "01a1058e-f14f-7684-87eb-3dc885955552"
	upload := func(session, name, contentType string, content []byte) {
		t.Helper()
		response := multipartRequest(t, handler, listedFilesPath(session), map[string]string{"name": name},
			name, contentType, content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s to %s: status=%d body=%s", name, session, response.Code, response.Body.String())
		}
	}
	upload(agentSession, "shot.png", "image/png", pngBytes("first"))
	upload(agentSession, "notes.txt", "text/plain", []byte("plain"))
	upload(agentSession, "shot.png", "image/png", pngBytes("second"))
	upload(other, "theirs.png", "image/png", pngBytes("theirs"))

	list := func(session string) []model.Artifact {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, listedFilesPath(session), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		return decodeBody[[]model.Artifact](t, response)
	}

	type listed struct {
		slug, name, kind string
		versions         int
	}
	for session, want := range map[string][]listed{
		agentSession: {{"notes-txt", "notes.txt", "file", 1}, {"shot-png", "shot.png", "image", 2}},
		other:        {{"theirs-png", "theirs.png", "image", 1}},
	} {
		got := list(session)
		if len(got) != len(want) {
			t.Fatalf("%s lists %d files, want %d: %+v", session, len(got), len(want), got)
		}
		for index, artifact := range got {
			expected := want[index]
			if artifact.Slug != expected.slug || artifact.Name != expected.name || artifact.Kind != expected.kind {
				t.Fatalf("%s's file %d = %s %q %s, want %s %q %s", session, index,
					artifact.Slug, artifact.Name, artifact.Kind, expected.slug, expected.name, expected.kind)
			}
			if artifact.SessionID == nil || *artifact.SessionID != session || artifact.IssueKey != nil ||
				artifact.RefKey != agentOwnerKey(session)+"/"+expected.slug {
				t.Fatalf("%s's file %s is owned by session %v, issue %v, at %s; want the conversation alone",
					session, expected.slug, artifact.SessionID, artifact.IssueKey, artifact.RefKey)
			}
			if len(artifact.Versions) != expected.versions ||
				artifact.Versions[len(artifact.Versions)-1].Number != expected.versions {
				t.Fatalf("%s's file %s carries versions %+v, want 1 to %d", session, expected.slug,
					artifact.Versions, expected.versions)
			}
		}
	}

	empty := dispatchRequest(t, handler, http.MethodGet, listedFilesPath("s-holds-nothing"), nil, "alice")
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("a conversation with no file: status=%d body=%s, want 200 []", empty.Code, empty.Body.String())
	}
	invalid := dispatchRequest(t, handler, http.MethodGet, listedFilesPath("s%20one"), nil, "alice")
	if invalid.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, invalid).Code != "INVALID_SESSION_ID" {
		t.Fatalf("a session id holding a space: status=%d body=%s, want 400 INVALID_SESSION_ID",
			invalid.Code, invalid.Body.String())
	}
}

func TestAnAgentsConversationListsOnlyItsNewestFiles(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const session = "s-many-files"
	held := agentArtifactsListMax + 1
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		select $1, 'file-' || n, 'file-' || n || '.png', 'image', '{"kind":"user","id":"alice"}',
			now() - make_interval(secs => $2::int - n)
		from generate_series(1, $2::int) as n
	`, session, held); err != nil {
		t.Fatalf("write the conversation's %d files: %v", held, err)
	}
	response := dispatchRequest(t, handler, http.MethodGet, listedFilesPath(session), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	got := decodeBody[[]model.Artifact](t, response)
	if len(got) != agentArtifactsListMax {
		t.Fatalf("a conversation holding %d files lists %d, want the newest %d", held, len(got), agentArtifactsListMax)
	}
	for index, artifact := range got {
		if want := fmt.Sprintf("file-%d", held-index); artifact.Slug != want {
			t.Fatalf("file %d of the list is %s, want %s: the list is the newest files, newest first", index, artifact.Slug, want)
		}
	}
}

func TestAgentFileListAdmitsExactlyTheCallersTheConversationReadAdmits(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	seedListedFile(t, rig.database)
	expectSameCallersAsConversationRead(t, rig, "the file list", listedSession, listedFilesPath(listedSession))
}

func TestAgentFileListRefusesACallerTheConversationReadRefuses(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedListedFile(t, database)

	for name, token := range map[string]string{
		"the deployment's shared token":     "agent-token",
		"a person's token holding no scope": personalTokenHolding(t, database),
	} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{"/api/v1/agents/" + listedSession + "/messages", listedFilesPath(listedSession)} {
				request := httptest.NewRequest(http.MethodGet, path, nil)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if code := apicode.OAuthScopeRequired.V1Name(); response.Code != http.StatusForbidden || decodeBody[refusalAnswer](t, response).Code != code {
					t.Fatalf("GET %s: status=%d body=%s, want 403 %s", path, response.Code, response.Body.String(), code)
				}
				if strings.Contains(response.Body.String(), listedFile) {
					t.Fatalf("GET %s refused the caller and named the file: %s", path, response.Body.String())
				}
			}
		})
	}

	admitted := dispatchRequest(t, handler, http.MethodGet, listedFilesPath(listedSession), nil, "alice")
	if admitted.Code != http.StatusOK {
		t.Fatalf("the person's browser: status=%d body=%s, want 200", admitted.Code, admitted.Body.String())
	}
	if got := decodeBody[[]model.Artifact](t, admitted); len(got) != 1 || got[0].Name != listedFile {
		t.Fatalf("the person's browser is answered %+v, want %s alone", got, listedFile)
	}
}
