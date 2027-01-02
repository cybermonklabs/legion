//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	apidocuments "github.com/cybermonklabs/legion/dispatch/internal/api/documents"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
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
			options := testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now()), DocumentTestHooks: true, BrowserPeers: true}
			var connect func(server string) roombus.Transport
			if row.elsewhere {
				connect = roomBus(t)
				options.Rooms = connect("the asked server")
				options.DocumentClock = clock.Real()
				options.RoomQueryDeadline = clock.DeadlineAt(testwait.Context(t).Deadline())
			}
			asked := newAgentDocumentTo(t, options)
			testwait.Eventually(t, "the document that its creation opened to close", func() bool {
				return asked.documents.CloseUnusedAfter(time.Minute) == nil && !asked.isOpen()
			})
			edited := asked
			if row.elsewhere {
				edited = asked.onAnotherServerOver(t, connect("the other server"))
				asked.hears(t)
				edited.hears(t)
				asker := roombus.New(connect("the test"), "the test", roombus.Options{})
				testwait.Eventually(t, "the other server to answer over the room bus", func() bool {
					return asker.Probe(testwait.Context(t), edited.documents.ProcessID()) == nil
				})
			}
			edited.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
			testserver.AwaitSettledDocuments(t, asked.database)
			edited.requireOpen(t, "that an agent edited", true, "after the edit and its save")
			if row.page {
				apitest.ConnectBrowserPeer(t, asked.documents, asked.artifactID)
			}
			makeUndecodable(t, asked.database, asked.artifactID)
			head := asked.storedHead(t)

			rebuild := apitest.DispatchRequest(t, asked.handler, http.MethodPost, "/api/v1/artifacts/"+asked.artifactID+"/rebuild", map[string]any{}, "alice")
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
			testserver.AwaitSettledDocuments(t, asked.database)
			for _, server := range []agentDocument{asked, edited} {
				requireReadsWhatIsStored(t, server.handler, server.database, server.artifactID, "One place holds the first edit and the second.")
			}
		})
	}
}

func roomBus(t *testing.T) (connect func(server string) roombus.Transport) {
	t.Helper()
	_, url := testnats.Start(t)
	return func(server string) roombus.Transport {
		t.Helper()
		rooms, err := envoybus.ConnectRooms(t.Name()+"/"+server, []string{url}, func(string) (string, bool) { return "", false },
			natscred.Credential{}, [][]byte{make([]byte, 32)})
		if err != nil {
			t.Fatalf("connect %s to the room bus: %v", server, err)
		}
		testcleanup.Add(t, func() {
			if err := rooms.Close(); err != nil {
				t.Errorf("close the room bus connection of %s: %v", server, err)
			}
		})
		testwait.Eventually(t, server+" to connect to the room bus", func() bool { return rooms.Connection() == envoybus.RoomConnected })
		return roombus.Over(rooms)
	}
}

func (d agentDocument) onAnotherServer(t *testing.T) agentDocument {
	t.Helper()
	return d.onAnotherServerOver(t, nil)
}

func (d agentDocument) onAnotherServerOver(t *testing.T, rooms roombus.Transport) agentDocument {
	t.Helper()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: storetest.SecondProcess(t, d.database), TestHooks: true, DocumentClock: clocktest.New(time.Now()), DocumentTestHooks: true, Rooms: rooms,
	})
	return agentDocument{handler: handler, database: d.database, documents: deps.Docs.(*docs.Service), artifactID: d.artifactID}
}

func (d agentDocument) hears(t *testing.T) {
	t.Helper()
	apitest.RunDocumentRoomSync(t, d.database, d.documents)
}

//nolint:paralleltest // CountStoredWorkForTest counts the decodes of the whole process.
func TestAKeptDocumentTakesOnlyTheRowsOfAnotherServer(t *testing.T) {
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	here := newAgentDocument(t)
	there := here.onAnotherServer(t)
	here.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
	head := here.storedHead(t)
	testserver.AwaitSettledDocuments(t, here.database)
	there.mustEdit(t, next, "the first edit", "the first edit and the second")
	testserver.AwaitSettledDocuments(t, here.database)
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
	testserver.AwaitSettledDocuments(t, here.database)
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
		deletes  int64
		want     string
	}{
		{name: "rebuilt", replace: rebuild, want: "An older copy holds the next edit."},
		{name: "rebuilt_and_signaled", replace: rebuild, signaled: true, want: "An older copy holds the next edit."},
		{name: "deleted_and_restored", deletes: 1, want: "One place holds the next edit.", replace: func(t *testing.T, here agentDocument) {
			t.Helper()
			markDeletedAndRestored(t, here.onAnotherServer(t).handler, here.database, here.artifactID, 1)
		}},
		{name: "compacted_elsewhere", want: "One place holds the next edit and another server's.", replace: func(t *testing.T, here agentDocument) {
			t.Helper()
			here.onAnotherServer(t).mustEdit(t, next, "the first edit", "the first edit and another server's")
			testserver.AwaitSettledDocuments(t, here.database)
			if _, err := docs.NewPgVersioned(here.database).Compact(context.Background(), here.artifactID, 1); err != nil {
				t.Fatalf("compact the document on the other server: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			here := newAgentDocumentTo(t, testserver.TestServerOptions{
				TestHooks: true, DocumentClock: clocktest.New(time.Now()), DocumentTestHooks: true,
			})
			here.mustEdit(t, agent, "One place is open.", editedOnce)
			testserver.AwaitSettledDocuments(t, here.database)
			row.replace(t, here)
			here.deletes = row.deletes
			here.requireOpen(t, "of the old history", true, "before the next edit")
			here.parkEditAt(t, docs.PauseBeforeLock)
			here.parkEditAt(t, docs.PauseAfterCommit)

			history := here.storedBytesAfter(t, 0)
			var decoded atomic.Int64
			defer docs.CountStoredWorkForTest(func(work docs.StoredWork) {
				if work.Kind == docs.StoredDecode {
					decoded.Add(int64(work.Bytes))
				}
			})()
			answered := here.startEdit(t, next, "the first edit", "the next edit", nil)
			here.awaitParked(t, docs.PauseBeforeLock)
			if row.signaled {
				here.hears(t)
				testwait.Eventually(t, "the signal to close the document of the old history", func() bool { return !here.isOpen() })
			}
			loaded := decoded.Load()
			here.release(t, docs.PauseBeforeLock)
			here.awaitParked(t, docs.PauseAfterCommit)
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
			testserver.AwaitSettledDocuments(t, here.database)
			requireReadsWhatIsStored(t, here.handler, here.database, here.artifactID, row.want)
		})
	}
}

func (d agentDocument) startEdit(t *testing.T, session, find, with string, precondition map[string]string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- d.edit(t, session, find, with, precondition) }()
	return answered
}

func (d agentDocument) parkEditAt(t *testing.T, point docs.LiveWritePausePoint) {
	t.Helper()
	if err := d.documents.ArmLiveWritePause(d.artifactID, point); err != nil {
		t.Fatalf("arm the pause %s: %v", point, err)
	}
	testcleanup.Add(t, func() { _, _ = d.documents.ReleaseLiveWritePause(d.artifactID, point) })
}

func (d agentDocument) awaitParked(t *testing.T, point docs.LiveWritePausePoint) {
	t.Helper()
	if err := d.documents.AwaitLiveWriteParked(testwait.Context(t), d.artifactID, point); err != nil {
		t.Fatalf("the edit never parked at %s: %v", point, err)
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

func newOpenPageDocument(t *testing.T) agentDocument {
	t.Helper()
	return newAgentDocumentTo(t, testserver.TestServerOptions{
		DocumentClock: clocktest.New(time.Now()), DocumentTestHooks: true, BrowserPeers: true,
	})
}

func requireAnswered(t *testing.T, what string, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	response := testwait.Receive(t, what+" to answer", answered)
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return response
}

func (d agentDocument) failFirstCommit(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, d.database, "a failure of the document's next commit", `
		create sequence kept_document_commits;
		create function fail_the_first_kept_document_commit() returns trigger language plpgsql as $$
		begin
			if nextval('kept_document_commits') = 1 then
				raise exception 'the test fails this commit';
			end if;
			return null;
		end $$;
		create constraint trigger fail_the_first_kept_document_commit after insert on doc_updates
		deferrable initially deferred for each row when (new.artifact_id = '`+d.artifactID+`')
		execute function fail_the_first_kept_document_commit();`)
}

func TestAKeptDocumentNeverHoldsAFailedEdit(t *testing.T) {
	t.Parallel()
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	const failed = "the edit whose commit fails"
	kept := func(t *testing.T) agentDocument {
		t.Helper()
		document := newAgentDocument(t)
		document.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
		testserver.AwaitSettledDocuments(t, document.database)
		document.requireOpen(t, "that an agent edited", true, "before the edit that fails")
		return document
	}
	requireNoFailedText := func(t *testing.T, document agentDocument, holds string) {
		t.Helper()
		requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, holds)
		if text := readDocumentText(t, document.handler, document.artifactID); strings.Contains(text, failed) {
			t.Errorf("a read holds the text of the edit whose commit failed: %q", text)
		}
	}
	t.Run("the_commit_fails", func(t *testing.T) {
		t.Parallel()
		document := kept(t)
		document.failFirstCommit(t)
		if response := document.edit(t, next, "the first edit", failed, nil); response.Code < http.StatusInternalServerError {
			t.Fatalf("the edit whose commit fails: status=%d body=%s, want a failure of the server", response.Code, response.Body.String())
		}
		requireNoFailedText(t, document, "One place holds the first edit.")
		document.mustEdit(t, next, "the first edit", "the first edit and the next")
		testserver.AwaitSettledDocuments(t, document.database)
		requireNoFailedText(t, document, "One place holds the first edit and the next.")
	})
	t.Run("a_second_edit_waits_while_the_first_fails", func(t *testing.T) {
		t.Parallel()
		document := kept(t)
		_, token, err := document.documents.TextWithToken(context.Background(), document.artifactID)
		if err != nil {
			t.Fatalf("read the document's token: %v", err)
		}
		document.failFirstCommit(t)
		document.parkEditAt(t, docs.PauseAfterFirstAppend)
		first := document.startEdit(t, agent, "the first edit", failed, nil)
		document.awaitParked(t, docs.PauseAfterFirstAppend)
		second := document.startEdit(t, next, "the first edit", "the first edit and the second", map[string]string{"document": token})
		testwait.Eventually(t, "the second edit to wait for its turn", func() bool {
			return document.database.Pool.WritersInMemoryForTest() == 1
		})
		document.release(t, docs.PauseAfterFirstAppend)
		if response := testwait.Receive(t, "the first edit to answer", first); response.Code < http.StatusInternalServerError {
			t.Fatalf("the first edit, whose commit fails: status=%d body=%s, want a failure of the server", response.Code, response.Body.String())
		}
		requireAnswered(t, "the second edit, at its first try,", second)
		testserver.AwaitSettledDocuments(t, document.database)
		requireNoFailedText(t, document, "One place holds the first edit and the second.")
	})
	t.Run("the_commit_lands_unconfirmed", func(t *testing.T) {
		t.Parallel()
		document := kept(t)
		if err := document.documents.LoseNextCommitAnswer(document.artifactID); err != nil {
			t.Fatal(err)
		}
		if response := document.edit(t, next, "the first edit", "the first edit and one unconfirmed", nil); response.Code == http.StatusOK {
			t.Fatalf("the edit whose commit was not confirmed answered %s, so nothing here is tested", response.Body.String())
		}
		requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, "One place holds the first edit and one unconfirmed.")
		document.mustEdit(t, agent, "one unconfirmed", "one unconfirmed, and the next")
		testserver.AwaitSettledDocuments(t, document.database)
		requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, "One place holds the first edit and one unconfirmed, and the next.")
	})
	t.Run("a_read_beside_the_commit", func(t *testing.T) {
		t.Parallel()
		document := kept(t)
		before := readDocumentText(t, document.handler, document.artifactID)
		document.parkEditAt(t, docs.PauseAfterFirstAppend)
		document.parkEditAt(t, docs.PauseAfterCommit)
		edited := document.startEdit(t, next, "the first edit", "the first edit and the second", nil)
		document.awaitParked(t, docs.PauseAfterFirstAppend)
		if text := readDocumentText(t, document.handler, document.artifactID); text != before {
			t.Errorf("a read before the commit answers %q, want the text before the edit", text)
		}
		document.release(t, docs.PauseAfterFirstAppend)
		document.awaitParked(t, docs.PauseAfterCommit)
		requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, "One place holds the first edit and the second.")
		document.release(t, docs.PauseAfterCommit)
		requireAnswered(t, "the edit", edited)
		requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, "One place holds the first edit and the second.")
	})
}

func TestACommentAndTwoEditsOfAKeptDocumentAreAllStored(t *testing.T) {
	t.Parallel()
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	document := newAgentDocument(t)
	there := document.onAnotherServer(t)
	document.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
	testserver.AwaitSettledDocuments(t, document.database)
	document.parkEditAt(t, docs.PauseAfterCommit)
	first := document.startEdit(t, agent, "the first edit", "the first edit and the second", nil)
	document.awaitParked(t, docs.PauseAfterCommit)
	second := document.startEdit(t, next, "Paragraph 1 holds", "Paragraph 1 now holds", nil)
	testwait.Eventually(t, "the second edit to wait for its turn", func() bool {
		return document.database.Pool.WritersInMemoryForTest() == 1
	})
	there.parkEditAt(t, docs.PauseAfterFirstAppend)
	commented := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		commented <- apitest.DispatchRequest(t, there.handler, http.MethodPost, "/api/v1/issues/"+document.issueKey(t)+"/comments", map[string]any{
			"body": "Why does nobody edit it?", "anchor": map[string]any{"artifact": "spec", "quote": "Paragraph 2 holds the place"},
		}, "alice")
	}()
	there.awaitParked(t, docs.PauseAfterFirstAppend)
	if !document.issueIsLocked(t) {
		t.Fatal("the comment on the other server does not hold the issue's lock, so nothing here is tested")
	}
	document.release(t, docs.PauseAfterCommit)
	requireAnswered(t, "the first edit, while the comment holds the lock,", first)
	there.release(t, docs.PauseAfterFirstAppend)
	requireAnswered(t, "the second edit", second)
	requireAnswered(t, "the comment", commented)
	testserver.AwaitSettledDocuments(t, document.database)
	requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID,
		"One place holds the first edit and the second.", "Paragraph 1 now holds the place that nobody edits.")
	var comments int
	if err := document.database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where anchor->>'artifact_id' = $1`, document.artifactID).Scan(&comments); err != nil || comments != 1 {
		t.Fatalf("the store holds %d comments on the document (%v), want 1", comments, err)
	}
}

func (d agentDocument) issueKey(t *testing.T) (issue string) {
	t.Helper()
	if err := d.database.Pool.QueryRow(context.Background(), `select issue_key from artifacts where id = $1`, d.artifactID).Scan(&issue); err != nil {
		t.Fatalf("read the document's issue: %v", err)
	}
	return issue
}

func (d agentDocument) issueIsLocked(t *testing.T) bool {
	t.Helper()
	var free bool
	if err := d.database.Pool.QueryRow(context.Background(), `select pg_try_advisory_xact_lock($1, hashtext($2::text))`,
		store.OwnerLockNamespace, store.IssueOwner(d.issueKey(t)).LockKey()).Scan(&free); err != nil {
		t.Fatalf("try the issue's lock: %v", err)
	}
	return !free
}

func TestAPageAndAnAgentEditAKeptDocument(t *testing.T) {
	t.Parallel()
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	const typed = "The page's line."
	document := newOpenPageDocument(t)
	document.mustEdit(t, agent, "One place is open.", "One place holds the first edit.")
	testserver.AwaitSettledDocuments(t, document.database)
	page := apitest.ConnectBrowserPeer(t, document.documents, document.artifactID)
	testcleanup.Add(t, page.Close)
	if err := document.documents.HoldRoomPersistence(document.artifactID, time.Hour); err != nil {
		t.Fatalf("hold the page's text from the store: %v", err)
	}
	release := func() {
		if err := document.documents.ReleaseRoomPersistenceHold(document.artifactID); err != nil {
			t.Errorf("let the page's text into the store: %v", err)
		}
	}
	testcleanup.Add(t, release)
	page.AppendParagraph(t, typed+"\n")
	testwait.Eventually(t, "the page's text to reach the open document", func() bool {
		return strings.Contains(readDocumentText(t, document.handler, document.artifactID), typed)
	})
	if stored := apitest.StoredDocumentText(t, document.database, document.artifactID); strings.Contains(stored, typed) {
		t.Fatal("the page's text was stored before the agent's edit, so nothing here is tested")
	}

	edited := requireAnswered(t, "the agent's edit beside the page", document.startEdit(t, next, "the first edit", "the first edit and the second", nil))
	version := apitest.DecodeBody[apidocuments.EditArtifactResponse](t, edited).Version
	if version == nil {
		t.Fatalf("the agent's edit stored no version: %s", edited.Body.String())
	}
	var text string
	if err := document.database.Pool.QueryRow(context.Background(),
		`select markdown from artifact_versions where artifact_id = $1 and number = $2`, document.artifactID, version.Number).Scan(&text); err != nil {
		t.Fatalf("read the version of the agent's edit: %v", err)
	}
	const agents = "One place holds the first edit and the second."
	if !strings.Contains(text, typed) || !strings.Contains(text, agents) {
		t.Errorf("version %d ends in %q, want the page's text and the agent's", version.Number, text[max(0, len(text)-200):])
	}
	page.Barrier(t)
	if shown := apitest.RenderDocument(t, page.Doc); !strings.Contains(shown, typed) || !strings.Contains(shown, agents) {
		t.Errorf("the page ends in %q, want its own text and the agent's", shown[max(0, len(shown)-200):])
	}
	release()
	testserver.AwaitSettledDocuments(t, document.database)
	requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, typed, agents)
}

func TestAPageThatOpensBesideAnAgentsEditLeavesOnlyStoredText(t *testing.T) {
	t.Parallel()
	const agent, next = "session-0123456789abcdef", "session-fedcba9876543210"
	const typed = "The page's line."
	closed := func(t *testing.T) agentDocument {
		t.Helper()
		document := newOpenPageDocument(t)
		if err := document.documents.Evict(context.Background(), document.artifactID); err != nil {
			t.Fatalf("close the document before the edit: %v", err)
		}
		return document
	}
	closeThenEdit := func(t *testing.T, document agentDocument, page *apitest.SyncedPeer) {
		t.Helper()
		page.CloseAndWait(t)
		testserver.AwaitSettledDocuments(t, document.database)
		document.requireOpen(t, "that an agent edited", true, "after the page has closed")
		document.mustEdit(t, next, "the first edit", "the first edit and the next")
		testserver.AwaitSettledDocuments(t, document.database)
		requireReadsWhatIsStored(t, document.handler, document.database, document.artifactID, typed, "One place holds the first edit and the next.")
	}
	t.Run("typed_and_closed", func(t *testing.T) {
		t.Parallel()
		document := closed(t)
		document.parkEditAt(t, docs.PauseBeforeLock)
		edited := document.startEdit(t, agent, "One place is open.", "One place holds the first edit.", nil)
		document.awaitParked(t, docs.PauseBeforeLock)
		page := apitest.ConnectBrowserPeer(t, document.documents, document.artifactID)
		testcleanup.Add(t, page.Close)
		page.AppendParagraph(t, typed+"\n")
		page.Barrier(t)
		document.release(t, docs.PauseBeforeLock)
		requireAnswered(t, "the agent's edit", edited)
		page.Barrier(t)
		if shown := apitest.RenderDocument(t, page.Doc); !strings.Contains(shown, typed) || !strings.Contains(shown, "One place holds the first edit.") {
			t.Errorf("the page ends in %q, want its own text and the agent's", shown[max(0, len(shown)-200):])
		}
		closeThenEdit(t, document, page)
	})
	t.Run("still_opening_at_the_commit", func(t *testing.T) {
		t.Parallel()
		document := closed(t)
		if err := document.documents.ArmSocketPause(document.artifactID, docs.SocketPauseBeforeToken); err != nil {
			t.Fatalf("arm the pause of the page's socket: %v", err)
		}
		letOpen := func() { _, _ = document.documents.ReleaseSocketPause(document.artifactID, docs.SocketPauseBeforeToken) }
		testcleanup.Add(t, letOpen)
		document.parkEditAt(t, docs.PauseBeforeLock)
		edited := document.startEdit(t, agent, "One place is open.", "One place holds the first edit.", nil)
		document.awaitParked(t, docs.PauseBeforeLock)
		go func() {
			if err := document.documents.AwaitSocketParked(testwait.Context(t), document.artifactID, docs.SocketPauseBeforeToken); err == nil {
				_, _ = document.documents.ReleaseLiveWritePause(document.artifactID, docs.PauseBeforeLock)
				<-edited
			}
			letOpen()
		}()
		page := apitest.ConnectBrowserPeer(t, document.documents, document.artifactID)
		testcleanup.Add(t, page.Close)
		if shown := apitest.RenderDocument(t, page.Doc); !strings.Contains(shown, "One place holds the first edit.") {
			t.Fatalf("the page opened with %q, want the edit that was committed while it opened", shown[max(0, len(shown)-200):])
		}
		page.AppendParagraph(t, typed+"\n")
		page.Barrier(t)
		closeThenEdit(t, document, page)
	})
}
