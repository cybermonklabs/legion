//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
				asked.hears(t)
				edited.hears(t)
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

// onAnotherServer answers the same document on a second server that shares its database. A server
// hears of the other's rows only after hears.
func (d agentDocument) onAnotherServer(t *testing.T) agentDocument {
	t.Helper()
	handler, _, deps := newTestServer(t, testServerOptions{
		store: storetest.SecondProcess(t, d.database), documentClock: clocktest.New(time.Now()), docsTestOptions: docsTestOptions{documentTestHooks: true},
	})
	return agentDocument{handler: handler, database: d.database, documents: deps.Docs.(*docs.Service), artifactID: d.artifactID}
}

func (d agentDocument) hears(t *testing.T) {
	t.Helper()
	runDocumentRoomSync(t, d.database, d.documents)
}

//nolint:paralleltest // CountStoredWorkForTest counts the decodes of the whole process.
func TestAKeptDocumentTakesOnlyTheRowsOfAnotherServer(t *testing.T) {
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	here := newAgentDocument(t)
	there := here.onAnotherServer(t)
	here.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
	head := here.storedHead(t)
	awaitSettledDocuments(t, here.database)
	there.mustEdit(t, next, "the first edit", "the first edit and the second")
	awaitSettledDocuments(t, here.database)
	here.requireOpen(t, "that an agent edited", true, "before its next edit")
	there.requireOpen(t, "that an agent edited on the other server", true, "after that edit and its save")

	since := here.storedBytesAfter(t, head)
	decoded := decodedDuring(func() {
		here.mustEdit(t, agent, "the first edit and the second", "the first edit, the second and the third")
	})
	if decoded == 0 {
		t.Fatal("the edit decoded nothing, so the open document held the other server's row before it, and nothing here is tested")
	}
	if decoded > since {
		t.Errorf("the edit decoded %d bytes, want at most the %d stored since the first edit: it loaded the document again", decoded, since)
	}
	awaitSettledDocuments(t, here.database)
	requireReadsWhatIsStored(t, here.handler, here.database, here.artifactID, "One place holds the first edit, the second and the third.")
}

//nolint:paralleltest // CountStoredWorkForTest counts the decodes of the whole process.
func TestAKeptDocumentOfAnOldHistoryIsNotUsed(t *testing.T) {
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	const editedOnce, rebuilt = "One place holds the first edit.", "An older copy holds the first edit.\n"
	rebuild := func(t *testing.T, here agentDocument) {
		t.Helper()
		if err := docs.RebuildStoredHistoryForTest(context.Background(), here.database, here.artifactID, rebuilt); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name     string
		replace  func(t *testing.T, here agentDocument)
		signaled bool
		want     string
	}{
		{name: "rebuilt", replace: rebuild, want: "An older copy holds the next edit."},
		{name: "rebuilt_and_signaled", replace: rebuild, signaled: true, want: "An older copy holds the next edit."},
		{name: "deleted_and_restored", want: "One place holds the next edit.", replace: func(t *testing.T, here agentDocument) {
			t.Helper()
			markDeletedAndRestored(t, here.handler, here.database, here.artifactID, 1)
		}},
		{name: "compacted_elsewhere", want: "One place holds the next edit and another server's.", replace: func(t *testing.T, here agentDocument) {
			t.Helper()
			here.onAnotherServer(t).mustEdit(t, next, "the first edit", "the first edit and another server's")
			awaitSettledDocuments(t, here.database)
			if _, err := docs.NewPgVersioned(here.database).Compact(context.Background(), here.artifactID, 1); err != nil {
				t.Fatalf("compact the document on the other server: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			here := newAgentDocumentTo(t, testServerOptions{
				testHooks: true, documentClock: clocktest.New(time.Now()), docsTestOptions: docsTestOptions{documentTestHooks: true},
			})
			here.mustEdit(t, agent, "One place is open.", editedOnce)
			awaitSettledDocuments(t, here.database)
			row.replace(t, here)
			here.requireOpen(t, "of the old history", true, "before the next edit")
			for _, point := range []docs.LiveWritePausePoint{docs.PauseBeforeLock, docs.PauseAfterCommit} {
				if err := here.documents.ArmLiveWritePause(here.artifactID, point); err != nil {
					t.Fatalf("arm the pause %s: %v", point, err)
				}
				testcleanup.Add(t, func() { _, _ = here.documents.ReleaseLiveWritePause(here.artifactID, point) })
			}

			history := here.storedBytesAfter(t, 0)
			var decoded atomic.Int64
			defer docs.CountStoredWorkForTest(func(work docs.StoredWork) {
				if work.Kind == docs.StoredDecode {
					decoded.Add(int64(work.Bytes))
				}
			})()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- here.edit(t, next, "the first edit", "the next edit", nil) }()
			if err := here.documents.AwaitLiveWriteParked(testwait.Context(t), here.artifactID, docs.PauseBeforeLock); err != nil {
				t.Fatalf("the edit never parked before its lock: %v", err)
			}
			if row.signaled {
				here.hears(t)
				testwait.Eventually(t, "the signal to close the document of the old history", func() bool { return !here.isOpen() })
			}
			loaded := decoded.Load()
			here.release(t, docs.PauseBeforeLock)
			if err := here.documents.AwaitLiveWriteParked(testwait.Context(t), here.artifactID, docs.PauseAfterCommit); err != nil {
				t.Fatalf("the edit never parked after its commit: %v", err)
			}
			committed := decoded.Load()
			here.release(t, docs.PauseAfterCommit)
			response := testwait.Receive(t, "the edit to answer", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("the edit of the document whose history was replaced: status=%d body=%s", response.Code, response.Body.String())
			}
			if committed != loaded {
				t.Errorf("the edit decoded %d bytes between its lock and its commit, want none", committed-loaded)
			}
			if all := decoded.Load(); all > history {
				t.Errorf("the edit decoded %d bytes, want at most the whole stored history of %d once", all, history)
			}
			awaitSettledDocuments(t, here.database)
			requireReadsWhatIsStored(t, here.handler, here.database, here.artifactID, row.want)
		})
	}
}

func (d agentDocument) release(t *testing.T, point docs.LiveWritePausePoint) {
	t.Helper()
	if released, err := d.documents.ReleaseLiveWritePause(d.artifactID, point); err != nil || !released {
		t.Fatalf("release the edit parked at %s = %t, %v", point, released, err)
	}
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
