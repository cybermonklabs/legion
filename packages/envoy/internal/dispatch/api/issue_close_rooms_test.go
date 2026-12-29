package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func runDocumentRoomSync(t *testing.T, database *store.Store, documentService *docs.Service) {
	t.Helper()
	listening := runDocumentRoomSyncDialing(t, documentService, documentListenerDial(database, documentService))
	testwait.Receive(t, "the document service's listener hub to listen", listening)
}

func documentListenerDial(database *store.Store, documentService *docs.Service) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, docs.ListenerApplicationPrefix+documentService.ProcessID())
	}
}

func runDocumentRoomSyncDialing(
	t *testing.T, documentService *docs.Service, dial func(context.Context) (*pgx.Conn, error),
) (listening <-chan struct{}) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "dispatch test", Dial: dial}
	run := documentService.RegisterRoomSync(hub)
	connected := make(chan struct{}, 1)
	hub.OnConnected(func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Add(2)
	go func() {
		defer running.Done()
		run(ctx)
	}()
	go func() {
		defer running.Done()
		hub.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Returns(t, "the document service's room sync and its listener hub to stop", running.Wait)
	})
	return connected
}

func TestClosingAnIssueClosesItsRoomsFromItsCommit(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store:    database,
			Identity: headerIdentity(database),
			Settle:   pastTheRun,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	runDocumentRoomSync(t, database, documentService)
	issue := createInteractionIssue(t, handler, "TEST", "Closing issue", "A spec")
	documentServer := httptest.NewServer(http.HandlerFunc(documentService.ServeHTTP))
	testcleanup.Add(t, documentServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(documentServer.URL, "http") + "/ws/doc/" + issue.PrimaryArtifactID
	connection, wsResponse, err := dialLive(t, gws.DefaultDialer, wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	body, err := json.Marshal(map[string]string{"status": "done"})
	if err != nil {
		t.Fatalf("encode close request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issue.Key, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}

	waitForDocumentConnectionClose(t, connection)
	if _, err := replaceDocumentText(
		database, documentService, issue.PrimaryArtifactID, "after", model.Actor{Kind: "user", ID: "alice"},
	); !errors.Is(err, docs.ErrIssueClosed) {
		t.Fatalf("write to the closed issue's document = %v, want ErrIssueClosed", err)
	}
}

func TestAKeystrokeWaitingOnASlowClosesDocumentLockIsStored(t *testing.T) {
	t.Parallel()
	const margin = 50 * time.Millisecond
	wrapper := &peerInsertDocs{}
	settles, otherClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Clock: settles})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		wrapper.API = documentService
		return wrapper
	})
	runDocumentRoomSync(t, database, documentService)
	registerTwoBuilds(t, database)
	issue := createInteractionIssue(t, handler, "TEST", "A slow close", closeDecision)
	settleNow(t, documentService, database, issue.PrimaryArtifactID, settles)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")

	second := storetest.SecondProcess(t, database)
	other := docs.New(docs.Deps{Store: second, Identity: headerIdentity(second), Settle: pastTheRun, CloseMargin: margin, Clock: otherClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	runDocumentRoomSync(t, second, other)
	peer := connectBrowserPeer(t, other, issue.PrimaryArtifactID)
	wrapper.insert = func() {
		waitPastOnTheDatabasesClock(t, database, margin)
		peer.appendToFirstParagraph(t, " typed during the close")
		waitForDocumentLockWaiter(t, database)
	}
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}

	testwait.Receive(t, "the close to end the browser's room on the other process", peer.connection().Ended)
	testwait.Until(t, "the keystroke typed while the close's write held the document's lock to be stored (the store's text)", func() (string, bool) {
		stored := storedDocumentText(t, database, issue.PrimaryArtifactID)
		return stored, strings.Contains(stored, "typed during the close")
	})
	peer.reconnect(t)
	scope, err := peer.connection().AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil {
		t.Fatalf("authenticate the reconnected browser: %v", err)
	}
	if scope != "readonly" {
		t.Fatalf("the browser reconnected to the closed issue's document with scope %q, want readonly", scope)
	}
}

func waitPastOnTheDatabasesClock(t *testing.T, database *store.Store, span time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `select pg_sleep($1)`, (span + 10*time.Millisecond).Seconds()); err != nil {
		t.Fatalf("wait %s on the database's clock: %v", span, err)
	}
}

func waitForDocumentLockWaiter(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "an append to wait on the document's lock (the sessions waiting)", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(context.Background(), database, "%pg_advisory%lock(hashtext($1))%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

func storedDocumentText(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select update from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the stored document updates: %v", err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the stored document updates: %v", err)
	}
	document := crdt.New()
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply a stored document update: %v", err)
		}
	}
	return renderDocument(t, document)
}

func waitForDocumentConnectionClose(t *testing.T, connection *gws.Conn) {
	t.Helper()
	closed := make(chan error, 1)
	go func() {
		for {
			if _, _, err := connection.ReadMessage(); err != nil {
				closed <- err
				return
			}
		}
	}()
	testwait.Receive(t, "the server to close the document connection once the issue closed", closed)
}
