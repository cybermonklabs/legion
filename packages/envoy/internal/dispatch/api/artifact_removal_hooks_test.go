//go:build testhooks

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Two document services run against one database, as two Dispatch processes do, and both hold a
// room of the same document. The delete goes through the first of them, and both rooms close: the
// delete's own transaction announces it to every process (docs.AnnounceDocumentRemoved), so the
// second process closes its room, and the deleting process evicts its own after the commit. Each
// person who held the room open has their socket closed, no append of either room reaches the
// database after the delete, and the document's row stays, marked. A build that evicts only on the
// deleting process fails here.
//
// A third process then holds a room of a second document with its notification hub between
// connections: the announcement reaches that process never, and the room goes when its next
// LISTEN stands, through the removal lane's own pass, which reads the rows of this process's rooms
// and finds this one deleted (docs.Service.recheckRemovedRooms). The catch-up lane's sweep closes
// none here, since the delete keeps the document's stored history. A build whose pass reads a
// deleted row as a live one keeps a resident room over a deleted document for the rest of that
// process's life.
//
// The deleting and the second process run their document services' timers on fake clocks at
// production's settle delay, which only the test's waits move: the wait for each process's room
// moves that process's clock, and once the rooms have closed the test runs every settlement
// either process still has armed (settleArmed) before it reads that neither process took the
// room up again. The third process settles past the run (pastTheRun): no wait of the test needs a
// settlement of it.
func TestADeletedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	deletingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: deletingClock})
	deleting, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	runDocumentRoomSync(t, database, deleting)
	// The second process: a document service of its own on a second pool, as cmd/dispatch runs
	// one, hearing the first's announcements over the database alone.
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: secondStore, Identity: headerIdentity(secondStore), Clock: holdingClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	runDocumentRoomSync(t, secondStore, holding)

	issue := createInteractionIssue(t, handler, "ROOM", "A document two processes hold", "The spec.\n")
	document := emptyDocument(t, handler, issue.Key, "Room notes")

	// A person opens the document on the second process, which loads its room there: the room a
	// delete on the other process must close.
	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+document.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	// Each process is read holding a room of the document, so what is said of the two rooms after
	// the delete is said of rooms that existed. The deleting process loads its own in the
	// settlement the document's making armed on its clock, which the wait runs by moving that
	// clock (awaitSettledOn), as time passing would; the second loaded its own for the socket. A
	// room query that settlement asks of the second process is answered at once, since the second
	// process's room holds nothing it has not stored.
	for _, process := range []struct {
		what    string
		service *docs.Service
		clock   *clocktest.Fake
	}{
		{what: "the deleting process", service: deleting, clock: deletingClock},
		{what: "the second process", service: holding, clock: holdingClock},
	} {
		if _, err := process.service.Text(ctx, document.ID); err != nil {
			t.Fatalf("%s reads the live document: %v", process.what, err)
		}
		awaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the delete must close (the rooms it holds)", process.what, document.ID),
			func() ([]string, bool) {
				rooms := process.service.ResidentRooms()
				return rooms, slices.Contains(rooms, document.ID)
			}, process.clock)
	}
	appends := documentAppendCount(t, database, document.ID)

	removedDocument(t, handler, document.ID)

	// The second process hears the delete over the database and closes its room. The wait is for
	// the notification's trip, not for a retry: nothing announces this twice.
	testwait.Until(t, fmt.Sprintf("the second process to close its room of the deleted document %s (the rooms it holds)", document.ID),
		func() ([]string, bool) {
			rooms := holding.ResidentRooms()
			return rooms, !slices.Contains(rooms, document.ID)
		})
	if rooms := deleting.ResidentRooms(); slices.Contains(rooms, document.ID) {
		t.Fatalf("the deleting process still holds the room of %s: %v", document.ID, rooms)
	}
	// The person who held it open on the second process is left holding no live room: the close
	// takes their socket with it.
	waitForDocumentConnectionClose(t, connection)
	// No append of either room reached the database after the delete, and neither process takes
	// the room up again. Every settlement either process still had armed at the delete runs now,
	// with each one those arm in their turn (settleArmed), so a timer an eviction left armed has
	// fired, and its settlement returned, before the one read below: doc_updates holds what it
	// held before the delete, and no room of the document is resident anywhere. A room query such
	// a settlement asks of the other process is answered at once, by a process that holds no room
	// of the document settled, and the clocks move one at a time, so no wait for an answer rests
	// on a move of the other clock.
	settleArmed(t, "the settlements the two processes had armed at the delete to run", deletingClock, holdingClock)
	if documentAppendCount(t, database, document.ID) != appends ||
		slices.Contains(holding.ResidentRooms(), document.ID) ||
		slices.Contains(deleting.ResidentRooms(), document.ID) {
		t.Fatalf("after the delete of %s the store holds %d appends of it, want the %d it held before; the second process holds the rooms %v and the deleting process %v",
			document.ID, documentAppendCount(t, database, document.ID), appends, holding.ResidentRooms(), deleting.ResidentRooms())
	}
	requireDeletedBy(t, database, document.ID, "user", "alice")

	// The third case: every process that holds a room, and not every process listening when the
	// delete commits. A third process holds a room of a second document while its notification
	// hub is between connections, so the announcement reaches it never; the removal lane's pass
	// after its next LISTEN reads the room's row deleted and closes it.
	second := emptyDocument(t, handler, issue.Key, "Notes a third process holds")
	thirdStore := storetest.SecondProcess(t, database)
	third := docs.New(docs.Deps{Store: thirdStore, Identity: headerIdentity(thirdStore), Settle: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), third) })
	// The hub's first dial fails and every later one waits on through, so this process hears
	// nothing until the test lets it dial, as TestAnIssueClosedWhileTheListenerWasDownClosesItsRoomsOnTheReconnect
	// drives the issue-open lane.
	through := make(chan struct{})
	var dials atomic.Int32
	dial := documentListenerDial(thirdStore, third)
	listening := runDocumentRoomSyncDialing(t, third, func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	})

	// A person opens the document on the third process, which loads its room there; a cold read
	// would load none.
	thirdServer := httptest.NewServer(http.HandlerFunc(third.ServeHTTP))
	testcleanup.Add(t, thirdServer.Close)
	thirdConnection, thirdResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(thirdServer.URL, "http")+"/ws/doc/"+second.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the third process: response=%#v err=%v", thirdResponse, err)
	}
	testcleanup.Add(t, func() { _ = thirdConnection.Close() })
	if _, err := third.Text(ctx, second.ID); err != nil {
		t.Fatalf("the third process reads the live document: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the third process to hold a room of %s, whose room the delete must close (the rooms it holds)", second.ID),
		func() ([]string, bool) {
			rooms := third.ResidentRooms()
			return rooms, slices.Contains(rooms, second.ID)
		})

	removedDocument(t, handler, second.ID)

	// The announcement was sent while the third process had no connection, so it reached nobody
	// there and is never sent again. Its hub is let through, and its LISTEN is waited for: what
	// closes the room now is the pass that LISTEN runs.
	close(through)
	testwait.Receive(t, "the third process's listener hub to listen after the test let its dial through", listening)
	testwait.Until(t, fmt.Sprintf("the third process, whose hub was between connections when %s was deleted, to close "+
		"its room of it once its LISTEN stood again: else it holds a resident room over a deleted document (the rooms it holds)",
		second.ID), func() ([]string, bool) {
		rooms := third.ResidentRooms()
		return rooms, !slices.Contains(rooms, second.ID)
	})
	waitForDocumentConnectionClose(t, thirdConnection)
	requireDeletedBy(t, database, second.ID, "user", "alice")
}

// documentAppendCount is how many stored appends the database holds of a document's room.
func documentAppendCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var appends int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::int from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&appends); err != nil {
		t.Fatalf("count the document's stored appends: %v", err)
	}
	return appends
}

// heldDeleteClose is a document service whose delete's own close of the document's room
// (docs.API's CloseDeletedRoom, which deleteArtifactAs calls once the delete has committed) says
// it was reached and then waits until release closes. The test makes one delete.
type heldDeleteClose struct {
	*docs.Service
	reached chan struct{}
	release chan struct{}
}

func (held *heldDeleteClose) CloseDeletedRoom(ctx context.Context, artifactID string) error {
	close(held.reached)
	<-held.release
	return held.Service.CloseDeletedRoom(ctx, artifactID)
}

// The delete closes the deleting process's room of its document after its commit
// (deleteArtifactAs), and that close can come late. Here it is held from the commit until the
// document has been restored and a person has opened it again, which loads a room of the live
// document. The late close reads the document live, under its owner's lock, and closes nothing:
// the room stays resident, its browser's socket open and served. A close that took whatever room
// the name held, as the delete's own close did before it read the mark, closed the restored
// document's room under that person.
func TestADeletesLateCloseLeavesTheRestoredDocumentsRoomOpen(t *testing.T) {
	t.Parallel()
	held := &heldDeleteClose{reached: make(chan struct{}), release: make(chan struct{})}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		held.Service = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: time.Hour})
		testcleanup.Add(t, func() { _ = held.Service.Shutdown(context.Background()) })
		return held
	})
	// Registered after the service's shutdown, so it runs first: a row that fails while the close
	// is held leaves no delete waiting on it.
	let := sync.OnceFunc(func() { close(held.release) })
	testcleanup.Add(t, let)
	issue := createInteractionIssue(t, handler, "LATE", "A document restored before its delete's close", "The spec.\n")
	document := emptyDocument(t, handler, issue.Key, "Late notes")

	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		deleted <- response
	}()
	testwait.Receive(t, "the delete to commit and reach its close of the document's room", held.reached)

	restoredDocument(t, handler, document.ID)
	peer := connectBrowserPeer(t, held.Service, document.ID)
	if rooms := held.ResidentRooms(); !slices.Contains(rooms, document.ID) {
		t.Fatalf("no room of %s is resident after a person opened the restored document: the rooms held are %v", document.ID, rooms)
	}

	let()
	if response := testwait.Receive(t, "the delete to answer once its close has returned", deleted); response.Code != http.StatusNoContent {
		t.Fatalf("delete document %s: status=%d body=%s, want 204", document.ID, response.Code, response.Body.String())
	}
	if rooms := held.ResidentRooms(); !slices.Contains(rooms, document.ID) {
		t.Fatalf("the delete's late close closed the room of %s, which its restore had brought back and a person had "+
			"opened since: the rooms held are %v", document.ID, rooms)
	}
	// The room answers the person's browser after the close: its socket is still served.
	peer.barrier(t)
}
