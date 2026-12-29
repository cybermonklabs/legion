package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const flagTestMarkdown = "Written before deletion.\n"

func writeFlagForDocumentTest(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
		t.Fatalf("set the document delete flag to %q: %v", value, err)
	}
}

func flagTestDocument(t *testing.T, handler http.Handler, issue, name string) string {
	t.Helper()
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue, name, flagTestMarkdown).Artifact
	return document.ID
}

func checkDocumentFlagAnswer(t *testing.T, step string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Errorf("%s: status=%d body=%s, want %d %s", step, response.Code, response.Body, status, code)
		return
	}
	if code != "" {
		if got, _ := refusalOf(t, response); got != code {
			t.Errorf("%s: refusal=%q body=%s, want %q", step, got, response.Body, code)
		}
	}
}

func checkDocumentFlagInRefusal(t *testing.T, step, text, excludedProject string) {
	t.Helper()
	hasFlag := strings.Contains(text, "document_delete")
	switch {
	case excludedProject == "":
		if hasFlag {
			t.Errorf("%s: error = %q, want no document_delete hint", step, text)
		}
	case !hasFlag || !strings.Contains(text, "off for project "+excludedProject):
		t.Errorf("%s: error = %q, want document_delete off for project %s", step, text, excludedProject)
	}
}

func TestTheFlagGatesDeleteAndRestore(t *testing.T) {
	t.Parallel()
	flag := filepath.Join(t.TempDir(), "document-delete")
	writeFlagForDocumentTest(t, flag, "off")
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: flag, settle: pastTheRun})
	selectedIssue := createInteractionIssue(t, handler, "SDCHECK", "Selected project", "The spec.\n")
	issue := selectedIssue.Key
	other := createInteractionIssue(t, handler, "OTHER", "Other project", "The spec.\n").Key
	for _, row := range []struct {
		name, flag string
		allows     [2]bool
	}{
		{"off", "off", [2]bool{false, false}},
		{"project", "project:SDCHECK", [2]bool{true, false}},
		{"on", "on", [2]bool{true, true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			writeFlagForDocumentTest(t, flag, row.flag)
			protected := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+selectedIssue.PrimaryArtifactID, nil, "alice")
			code := "ARTIFACT_NOT_UNTOUCHED"
			reason := "spec"
			if row.allows[0] {
				code = "ARTIFACT_NOT_DELETABLE"
				reason = "primary"
			}
			checkDocumentFlagAnswer(t, "delete the primary document", protected, http.StatusConflict, code)
			_, protectedText := refusalOf(t, protected)
			checkDocumentFlagInRefusal(t, "delete the primary document", protectedText, "")
			_, restriction, _ := strings.Cut(protectedText, ": ")
			if !strings.Contains(restriction, reason) {
				t.Errorf("delete the primary document: error = %q, want the primary-document reason %q", protectedText, reason)
			}
			for i, key := range []string{issue, other} {
				t.Run(key, func(t *testing.T) {
					id := flagTestDocument(t, handler, key, "Notes "+row.name+".md")
					artifact := "/api/v2/artifacts/" + id
					readText := func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id+"/text", nil, "alice")
					}
					checkLive := func(step string, deleteCount string) {
						t.Helper()
						response := readText()
						checkDocumentFlagAnswer(t, step, response, http.StatusOK, "")
						if response.Code != http.StatusOK {
							return
						}
						body := decodeBody[struct {
							Markdown    string          `json:"markdown"`
							DeleteCount json.RawMessage `json:"delete_count"`
						}](t, response)
						if body.Markdown != flagTestMarkdown || string(body.DeleteCount) != deleteCount {
							t.Errorf("%s: text = %q, delete_count = %s; want %q and %s", step, body.Markdown, body.DeleteCount, flagTestMarkdown, deleteCount)
						}
					}

					checkLive("before delete", "0")
					deleted := dispatchRequest(t, handler, http.MethodDelete, artifact, nil, "alice")
					if !row.allows[i] {
						checkDocumentFlagAnswer(t, "delete", deleted, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED")
						project := [2]string{"SDCHECK", "OTHER"}[i]
						_, text := refusalOf(t, deleted)
						checkDocumentFlagInRefusal(t, "delete", text, project)
						checkLive("after refused delete", "0")
						requireNoDeletionRow(t, database, id)
						markDeleted(t, database, id, 1)
						marked := readText()
						checkDocumentFlagAnswer(t, "before restoring a seeded mark", marked, http.StatusGone, "ARTIFACT_DELETED")
						_, text = refusalOf(t, marked)
						checkDocumentFlagInRefusal(t, "deleted text", text, project)
						restored := dispatchRequest(t, handler, http.MethodPost, artifact+"/restores", nil, "alice")
						checkDocumentFlagAnswer(t, "restore", restored, http.StatusConflict, "RESTORE_NOT_AVAILABLE")
						_, text = refusalOf(t, restored)
						checkDocumentFlagInRefusal(t, "restore", text, project)
						checkDocumentFlagAnswer(t, "after refused restore", readText(), http.StatusGone, "ARTIFACT_DELETED")
						return
					}

					checkDocumentFlagAnswer(t, "delete", deleted, http.StatusNoContent, "")
					marked := readText()
					checkDocumentFlagAnswer(t, "after delete", marked, http.StatusGone, "ARTIFACT_DELETED")
					_, text := refusalOf(t, marked)
					checkDocumentFlagInRefusal(t, "deleted text with restore enabled", text, "")
					if !strings.Contains(text, "dispatch artifact-restore") {
						t.Errorf("deleted text: error = %q, want the available restore command, not a flag refusal", text)
					}
					again := dispatchRequest(t, handler, http.MethodDelete, artifact, nil, "alice")
					checkDocumentFlagAnswer(t, "second delete", again, http.StatusNoContent, "")
					checkDocumentFlagAnswer(t, "after second delete", readText(), http.StatusGone, "ARTIFACT_DELETED")
					for _, step := range []string{"restore", "second restore"} {
						restored := dispatchRequest(t, handler, http.MethodPost, artifact+"/restores", nil, "alice")
						checkDocumentFlagAnswer(t, step, restored, http.StatusOK, "")
						checkLive("after "+step, "1")
					}

					var deletes, restores int
					if err := database.Pool.QueryRow(testwait.Context(t), `
						select count(*) filter (where type = 'artifact.removed'), count(*) filter (where type = 'artifact.restored')
						from events where issue_key = $1 and payload->'artifact'->>'id' = $2
					`, key, id).Scan(&deletes, &restores); err != nil {
						t.Fatalf("read the document's delete and restore events: %v", err)
					}
					if deletes != 1 || restores != 1 {
						t.Errorf("after two deletes and two restores: %d delete events and %d restore events, want one of each", deletes, restores)
					}
				})
			}
		})
	}
}

func TestTheTextReadSaysWhetherDeleteServes(t *testing.T) {
	t.Parallel()
	flag := filepath.Join(t.TempDir(), "document-delete")
	writeFlagForDocumentTest(t, flag, "off")
	handler, _, _ := newTestServer(t, testServerOptions{documentDeleteFile: flag, settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "SDCHECK", "Selected project", "The spec.\n").Key
	other := createInteractionIssue(t, handler, "OTHER", "Other project", "The spec.\n").Key
	documents := [2]string{flagTestDocument(t, handler, issue, "Notes.md"), flagTestDocument(t, handler, other, "Notes.md")}
	for _, row := range []struct {
		name, flag string
		allows     [2]bool
	}{
		{"off", "off", [2]bool{false, false}},
		{"project", "project:SDCHECK", [2]bool{true, false}},
		{"on", "on", [2]bool{true, true}},
		{"off-again", "off", [2]bool{false, false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			writeFlagForDocumentTest(t, flag, row.flag)
			for i, id := range documents {
				path := "/api/v1/artifacts/" + id + "/text"
				response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				if response.Code != http.StatusOK {
					t.Errorf("GET %s: status=%d body=%s, want 200", path, response.Code, response.Body)
					continue
				}
				body := decodeBody[struct {
					DocumentDelete *bool `json:"document_delete"`
				}](t, response)
				switch got := body.DocumentDelete; {
				case got == nil:
					t.Errorf("GET %s: no document_delete boolean in %s, want %t", path, response.Body, row.allows[i])
				case *got != row.allows[i]:
					t.Errorf("GET %s: document_delete = %t, want %t", path, *got, row.allows[i])
				}
			}
		})
	}
}

func TestADeleteClosesAnEarlierPagesSocketWith4412(t *testing.T) {
	t.Parallel()
	flag := filepath.Join(t.TempDir(), "document-delete")
	writeFlagForDocumentTest(t, flag, "on")
	handler, database, deps := newTestServer(t, testServerOptions{documentDeleteFile: flag, documentSocket: true, settle: pastTheRun})
	runDocumentRoomSync(t, database, deps.Docs.(*docs.Service))
	issue := createInteractionIssue(t, handler, "SDCHECK", "Open document room", "The spec.\n").Key
	id := flagTestDocument(t, handler, issue, "Notes.md")
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)

	room := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + id
	pages := []struct {
		name               string
		version, creatable int
		capable            bool
		closeFrame         int
		peer               *docstest.Peer
	}{
		{name: "earlier page (v40.3.0)", version: 18, creatable: 16, closeFrame: 4412},
		{name: "current schema without the capability", version: pmdoc.SchemaVersion(), creatable: pmdoc.SchemaCreatable(), closeFrame: 4412},
		{name: "capable page", version: pmdoc.SchemaVersion(), creatable: pmdoc.SchemaCreatable(), capable: true, closeFrame: 4410},
	}
	for i := range pages {
		page := &pages[i]
		version := strconv.Itoa(page.version)
		query := url.Values{"schema_version": {version}, "schema_creatable": {strconv.Itoa(page.creatable)}, "delete_count": {"0"}}
		if page.capable {
			query.Set("web_capabilities", "document-delete")
		}
		want := docstest.ExpectedScope(t, database.Pool, id, query)
		if page.version == pmdoc.SchemaVersion() && want != "read-write" {
			t.Fatalf("%s must be able to write before the delete, predicted %s", page.name, want)
		}
		page.peer = docstest.Dial(t, room+"?"+query.Encode(), http.Header{"X-Dispatch-User": {"alice"}}, id, crdt.New())
		if scope, err := page.peer.AwaitAuthentication(t, version); err != nil || scope != want {
			t.Fatalf("%s admission: scope=%q err=%v, want %s", page.name, scope, err, want)
		}
	}
	for _, page := range pages {
		requireRoomOpen(t, page.name, page.peer)
	}

	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodDelete, server.URL+"/api/v2/artifacts/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("delete the open written document: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		body, err := io.ReadAll(response.Body)
		t.Fatalf("delete the open written document: status=%d body=%s body error=%v, want 204", response.StatusCode, body, err)
	}
	for _, page := range pages {
		testwait.Receive(t, page.name+" socket to close after DELETE", page.peer.Ended)
		if got := page.peer.CloseFrame(); got != page.closeFrame {
			t.Errorf("%s received close frame %d, want %d (%s)", page.name, got, page.closeFrame, page.peer.Ending())
		}
	}
}
