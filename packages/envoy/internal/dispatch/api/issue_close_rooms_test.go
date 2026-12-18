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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runDocumentRoomSync runs documentService's room sync on a listener hub of its own, as
// cmd/dispatch does, until the test ends, and returns once the hub's first LISTEN stands: a
// notification committed before that reaches nobody. Its one bound is the test binary's deadline
// (testwait.Receive).
func runDocumentRoomSync(t *testing.T, database *store.Store, documentService *docs.Service) {
	t.Helper()
	listening := runDocumentRoomSyncDialing(t, documentService, documentListenerDial(database, documentService))
	testwait.Receive(t, "the document service's listener hub to listen", listening)
}

// documentListenerDial is documentService's listener connection as cmd/dispatch dials it: a
// dedicated connection of database named for the process, which is what makes the process a
// member of the room sync.
func documentListenerDial(database *store.Store, documentService *docs.Service) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, docs.ListenerApplicationPrefix+documentService.ProcessID())
	}
}

// runDocumentRoomSyncDialing is runDocumentRoomSync over dial, the hub's own connection maker,
// and it waits for no LISTEN: a test whose hub cannot connect yet wraps documentListenerDial
// with a dial that fails or waits, and has to write while that hub is down. The channel takes a
// token on each LISTEN that stands, and drops one it has no room for. The test's cleanup stops
// the room sync and the hub and waits for both to return through the shared wait
// (testwait.Returns), so one that never stops fails the test by name.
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

// Closing an issue is durable the moment its transaction commits, and the commit itself tells
// every process's document rooms (migration 20261101181500's trigger,
// docs.Service.issueOpenChanged): the route makes no call of its own after it, so nothing about
// the request - a client that has hung up included - can keep a room taking edits from the
// browsers connected to it.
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

// A close's transaction writes closed_at, then withdraws the issue's open asks, writing their blocks
// into the issue's documents under each document's advisory lock, which it holds until it commits.
// It writes each block's state (docs.WriteIssueAskStates): while another build serves the
// attributes that build's pages read, and on a fleet of one build the ones a version keeps, since a
// close writes one version that changes only the server-owned attributes of the asks' blocks (R3).
// The test registers a process of each of two builds. A browser's keystroke in a room of such a
// document on another process waits on that lock, so it reaches the append gate only after the
// close committed. The keystroke was made before the close took effect, so it is stored however
// long the withdrawal took: the gate measures its close margin from the close's commit (the close
// stamps closed_at again just before it commits), not from the start of its transaction. The
// commit's notification then closes the room, and the browser reconnects read-only, holding the
// keystroke. Here the browser's process keeps a short close margin of its own
// (docs.Deps.CloseMargin), and the close holds its transaction open, after writing the withdrawn
// block, until the database's clock stands more than that margin past the moment the hold began,
// which is after the close's first stamp of closed_at (the start of its transaction): the browser
// types then, more than the margin after that stamp, so a gate that measured from it would refuse
// the keystroke. The keystroke is still taken before the close's last stamp, so the gate admits it
// whatever the margin is, and the margin's length decides no verdict.
func TestAKeystrokeWaitingOnASlowClosesDocumentLockIsStored(t *testing.T) {
	t.Parallel()
	// margin is the browser's process's close margin: short, so the hold below outlasts it in
	// milliseconds rather than in the deployment's two seconds (the docs package's closeMargin).
	const margin = 50 * time.Millisecond
	wrapper := &peerInsertDocs{}
	// The closing process's document service runs its timers on settles, a fake clock, at
	// production's settle delay: the spec's first settlement, which indexes the decision the close
	// withdraws, runs at once (settleNow), and no settlement of the close's own write runs before
	// the cleanup's, which the test needs none of. The same clock runs that process's wait for the
	// other process's answers to a room query (room_query.go), which nothing moves, so each flush
	// the close asks of the browser's process ends only at that process's answer. That process
	// answers a flush once every update its room held when asked is stored, and waits for that
	// within a bound on its own clock (roomQueries.query), so it runs on otherClock, a fake that
	// nothing moves either. On the real clock that bound is roomQueryWait, 500 ms, which the
	// keystroke's append can outlast on a loaded machine when the close's sweep asks its flush
	// after the commit (sweepClosedIssueAsks): the room then leaves the flush unanswered, and the
	// close waits for its answer until the test binary's deadline. Held, each flush is answered,
	// by a room that holds nothing unstored when it is asked (the flush before the withdrawal takes
	// the document's lock), or once the keystroke its append was holding has landed after the
	// close's commit. No timer of the browser's process that the test needs runs on otherClock:
	// its append's linger and its room's close wait on the real clock (StoreUpdateStored,
	// closeWhenFree), it asks no room query, which only a write through the API asks and the API
	// here is the closing process's, and it arms its settlements pastTheRun. What else its clock
	// times here is a bound a passing run ends before (an answer's or the awareness relay's send, a
	// cold read's fold, Shutdown's drain) or a compaction check, two minutes after an append, which
	// the test needs none of.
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

	// The browser's room is on another process, which hears the close from its commit.
	second := storetest.SecondProcess(t, database)
	other := docs.New(docs.Deps{Store: second, Identity: headerIdentity(second), Settle: pastTheRun, CloseMargin: margin, Clock: otherClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	runDocumentRoomSync(t, second, other)
	peer := connectBrowserPeer(t, other, issue.PrimaryArtifactID)
	wrapper.insert = func() {
		// The close's transaction stamped closed_at with the moment it began (now()), before its
		// withdrawal wrote the block and so before this hold, so the keystroke is typed more than
		// margin after that stamp.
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

// waitPastOnTheDatabasesClock waits on database's clock for more than span, from a moment no
// earlier than the call. It waits in the database, as the docs package's waitPastCloseMargin does,
// rather than sleeping on this process's clock: the append gate reads a close's age on the
// database's clock, and pg_sleep returns only once that clock stands its argument past the moment
// the sleep began.
func waitPastOnTheDatabasesClock(t *testing.T, database *store.Store, span time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `select pg_sleep($1)`, (span + 10*time.Millisecond).Seconds()); err != nil {
		t.Fatalf("wait %s on the database's clock: %v", span, err)
	}
}

// waitForDocumentLockWaiter returns once a session of database waits on a document's advisory lock
// (a room's append, lockRoom). Its one bound is the test binary's deadline (testwait.Until).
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

// storedDocumentText renders every stored update of artifactID, as a room loading it would hold it.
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

// waitForDocumentConnectionClose waits for the server to close a connected client's connection.
// The connection is read on a goroutine under no read deadline, and the wait's one bound is the
// test binary's deadline (testwait.Receive); the test's cleanup closes a connection the server
// left open, which ends that goroutine.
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
