//go:build testhooks

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARebuildClosesAKeptDocumentFirst(t *testing.T) {
	t.Parallel()
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	for _, row := range []struct {
		name            string
		elsewhere, page bool
	}{
		{name: "here"},
		{name: "on_another_server", elsewhere: true},
		{name: "a_page_has_it_open", page: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			asked := newAgentDocumentTo(t, testServerOptions{
				documentClock: clocktest.New(time.Now()), docsTestOptions: docsTestOptions{documentTestHooks: true, browserPeers: true},
			})
			testwait.Eventually(t, "the document that its creation opened to close", func() bool {
				return asked.documents.CloseUnusedAfter(time.Minute) == nil && !asked.isOpen()
			})
			edited := asked
			if row.elsewhere {
				edited = asked.onAnotherServer(t)
			}
			edited.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
			awaitSettledDocuments(t, asked.database)
			edited.requireOpen(t, "that an agent edited", true, "after the edit and its save")
			if row.page {
				connectBrowserPeer(t, asked.documents, asked.artifactID)
			}
			makeUndecodable(t, asked.database, asked.artifactID)
			head := asked.storedHead(t)

			rebuild := dispatchRequest(t, asked.handler, http.MethodPost, "/api/v1/artifacts/"+asked.artifactID+"/rebuild", map[string]any{}, "alice")
			if row.page {
				const open = "is open in this Dispatch process, or its last editor left it less than two minutes ago"
				if body := rebuild.Body.String(); rebuild.Code != http.StatusConflict || !strings.Contains(body, `"code":"DOCUMENT_LIVE"`) || !strings.Contains(body, open) {
					t.Fatalf("the rebuild beside a page: status=%d body=%s, want 409 DOCUMENT_LIVE and %q", rebuild.Code, body, open)
				}
				return
			}
			if rebuild.Code != http.StatusOK {
				t.Fatalf("the rebuild: status=%d body=%s, want 200", rebuild.Code, rebuild.Body.String())
			}
			edited.requireOpen(t, "that was rebuilt", false, "after the rebuild")
			edited.mustEdit(t, next, "the first edit", "the first edit and the second")
			if after := asked.storedHead(t); after <= head+1 {
				t.Fatalf("the stored head is %d after the rebuild and an edit, want the edit stored after the rebuilt text at %d", after, head+1)
			}
			awaitSettledDocuments(t, asked.database)
			for _, server := range []agentDocument{asked, edited} {
				requireReadsWhatIsStored(t, server.handler, server.database, server.artifactID, "One place holds the first edit and the second.")
			}
		})
	}
}

// onAnotherServer answers the same document on a second server that shares its database. Both hear
// each other.
func (d agentDocument) onAnotherServer(t *testing.T) agentDocument {
	t.Helper()
	second := storetest.SecondProcess(t, d.database)
	handler, _, deps := newTestServer(t, testServerOptions{
		store: second, documentClock: clocktest.New(time.Now()), docsTestOptions: docsTestOptions{documentTestHooks: true},
	})
	other := agentDocument{handler: handler, database: d.database, documents: deps.Docs.(*docs.Service), artifactID: d.artifactID}
	runDocumentRoomSync(t, d.database, d.documents)
	runDocumentRoomSync(t, second, other.documents)
	return other
}

func makeUndecodable(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with folded as (delete from doc_checkpoints where artifact_id = $1)
		update doc_updates set update = decode('deadbeef', 'hex')
		where artifact_id = $1 and version = (select max(version) from doc_updates where artifact_id = $1)
	`, artifactID); err != nil {
		t.Fatalf("make the document's newest stored row undecodable: %v", err)
	}
}
