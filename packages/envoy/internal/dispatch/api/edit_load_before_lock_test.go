//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAgentsEditKeepsAPagesWriteBetweenItsLoadAndItsLock(t *testing.T) {
	t.Parallel()
	for _, between := range []struct {
		name              string
		deleted, checkOff bool
	}{
		{name: "the_page_closed"},
		{name: "the_document_deleted_and_restored", deleted: true},
		{name: "the_document_deleted_and_restored_with_the_generation_check_off", deleted: true, checkOff: true},
	} {
		t.Run(between.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, testHooks: true, documentTestHooks: true, browserPeers: true})
			deps.SafeDeleteHooks.Set(safedeletehooks.Settings{GenerationCheckOff: between.checkOff})
			documents := deps.Docs.(*docs.Service)
			artifactID := createInteractionIssue(t, handler, "TEST", "Load before the lock", "before\n").PrimaryArtifactID
			if err := documents.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if err := documents.ArmLiveWritePause(artifactID, docs.PauseBeforeLock); err != nil {
				t.Fatalf("arm the pause before the lock: %v", err)
			}
			testcleanup.Add(t, func() { _, _ = documents.ReleaseLiveWritePause(artifactID, docs.PauseBeforeLock) })
			edited := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				edited <- sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
					"actor": sessionActor(), "ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
				})
			}()
			if err := documents.AwaitLiveWriteParked(testwait.Context(t), artifactID, docs.PauseBeforeLock); err != nil {
				t.Fatalf("the agent's edit never parked between its load and its lock: %v", err)
			}

			page := connectBrowserPeer(t, documents, artifactID)
			testcleanup.Add(t, page.close)
			page.appendParagraph(t, "page line\n")
			page.barrier(t)
			testwait.Until(t, "the page's line to reach the store", func() (string, bool) {
				tree, err := docs.StoredTreeForTest(context.Background(), database, artifactID)
				if err != nil {
					return err.Error(), false
				}
				markdown, err := pmdoc.Render(tree)
				return markdown, err == nil && strings.Contains(markdown, "page line")
			})
			if between.deleted {
				markDeletedAndRestored(t, handler, database, artifactID, 1)
			} else {
				page.closeAndWait(t)
				if err := documents.Evict(context.Background(), artifactID); err != nil {
					t.Fatalf("close the page's room: %v", err)
				}
			}
			if released, err := documents.ReleaseLiveWritePause(artifactID, docs.PauseBeforeLock); err != nil || !released {
				t.Fatalf("release the agent's parked edit = %t, %v", released, err)
			}

			response := testwait.Receive(t, "the agent's edit to answer once released", edited)
			text, token, err := documents.TextWithToken(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			if between.deleted && !between.checkOff {
				if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "DOCUMENT_DELETED_SINCE_READ" {
					t.Fatalf("the agent's edit made before the delete and the restore: status=%d body=%s, want 409 DOCUMENT_DELETED_SINCE_READ", response.Code, response.Body.String())
				}
				if !strings.Contains(text, "before") || strings.Contains(text, "after") || !strings.Contains(text, "page line") {
					t.Fatalf("the document reads %q, want the page's line and nothing of the refused edit", text)
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("the agent's edit: status=%d body=%s", response.Code, response.Body.String())
			}
			if !strings.Contains(text, "after") || strings.Contains(text, "before") || !strings.Contains(text, "page line") {
				t.Fatalf("the document reads %q, want the agent's edit and the page's line", text)
			}
			if answer := decodeBody[editArtifactResponse](t, response); answer.Token != token {
				t.Fatalf("the agent's edit answered the token %s, want the stored document's %s: it edited the document it loaded before the page's write", answer.Token, token)
			}
		})
	}
}
