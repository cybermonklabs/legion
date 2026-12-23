//go:build testhooks

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A rebuild from the latest saved version reads markdown the request did not send, so the route
// answers for what that version holds. A version holding an element this build does not know is
// 409 DOC_NEWER_CONTENT, as every other route over the document answers, and not 400
// INVALID_MARKDOWN. A version holding an element this build reads but may not create yet rebuilds:
// the seed only puts back content the document stored.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestARebuildFromTheLatestVersionAnswersForWhatThatVersionHolds(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("staged", false)
	if err != nil {
		t.Fatalf("stage a typed block this build reads and may not create: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, database, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	for _, c := range []struct {
		name, version, code string
		status              int
	}{
		{name: "newer content", version: "before\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n", code: "DOC_NEWER_CONTENT", status: http.StatusConflict},
		{name: "an element this build reads and cannot create", version: "before\n\n:::staged{#staged-1}\nBody.\n:::\n", status: http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": strings.ReplaceAll(c.name, " ", "-") + ".md", "content": "before\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
			}
			artifact := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifact.ID, c.version); err != nil {
				t.Fatalf("store the latest version: %v", err)
			}
			broken.failNextLoad(artifact.ID)
			rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/rebuild", map[string]any{}, "alice")
			if rebuilt.Code != c.status || (c.code != "" && !strings.Contains(rebuilt.Body.String(), `"code":"`+c.code+`"`)) {
				t.Fatalf("rebuild from the latest version: status=%d body=%s, want %d %s", rebuilt.Code, rebuilt.Body.String(), c.status, c.code)
			}
			if c.status != http.StatusOK {
				return
			}
			text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
			markdown := decodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, text).Markdown
			if text.Code != http.StatusOK || markdown != c.version {
				t.Fatalf("read the rebuilt document: status=%d body=%s, want the version's %q", text.Code, text.Body.String(), c.version)
			}
		})
	}
}

// The close's settlement loads the document's room, and the close's commit closes it on every
// process (migration 20261101181500's trigger, which room sync hears), so the rebuild that follows
// meets no live room and is refused for the closed issue alone.
func TestClosedIssueRebuildRefusesBeforeChangingTheDocument(t *testing.T) {
	t.Parallel()
	var broken *invalidLoadOnceStore
	handler, database, deps := newTestServer(t, testServerOptions{
		settle: time.Hour,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	documentService := deps.Docs.(*docs.Service)
	runDocumentRoomSync(t, database, documentService)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "closed.md", "content": "before\n",
	}, "alice")
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	waitUntil(t, "the closed issue's document room to leave residency after the close", func() bool {
		return !slices.Contains(documentService.ResidentRooms(), artifact.ID)
	})
	broken.failNextLoad(artifact.ID)
	rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/rebuild", map[string]any{"markdown": "changed\n"}, "alice")
	if rebuilt.Code != http.StatusConflict || !strings.Contains(rebuilt.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("closed issue rebuild: status=%d body=%s, want 409 ISSUE_CLOSED", rebuilt.Code, rebuilt.Body.String())
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("closed document after refused rebuild: status=%d body=%s, want unchanged before text", text.Code, text.Body.String())
	}
}
