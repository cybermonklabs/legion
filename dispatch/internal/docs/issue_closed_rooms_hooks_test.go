//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/jackc/pgx/v5"
)

func TestABrowserAppendOnAClosedIssueIsRefusedWithoutItsNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks = time.Hour, true
	service := newSeamService(t, deps)
	server := newTestServer(t, service)
	setRoomFaults(t, service, roombus.FaultSettings{
		RereadOff:    true,
		DropReceived: []roombus.Kind{roombus.KindRelay, roombus.KindSignal, roombus.KindQuery, roombus.KindOwner},
	})
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	var failed atomic.Bool
	service.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	alicesRoom := service.srv.GetDoc(artifactID)
	runRoomSync(t, newRoomSync(service))
	readCounters := func() RoomCounters {
		t.Helper()
		counters, err := service.RoomCounters(artifactID)
		if err != nil {
			t.Fatalf("read the room counters: %v", err)
		}
		return counters
	}
	before := readCounters()
	requireUnnotifiedOpen := func() {
		t.Helper()
		state := service.lockExistingState(artifactID)
		if state == nil {
			t.Fatal("the room lost the open admission before the refused append")
		}
		open := !state.closed
		service.unlockState(artifactID, state)
		if !open {
			t.Fatal("the room learned the close before the browser's late append")
		}
	}
	requireUnnotifiedOpen()

	writeIssueClosed(t, database, "DOC-1", true)
	waitPastCloseMargin(t, database, "DOC-1")
	requireUnnotifiedOpen()
	requireRoomAnswers(t, alice, "with every wake and reread off the browser keeps its old admission")
	head := storedHead(t, database, artifactID)
	typeOver(t, alice, "before", "typed after the close")
	testwait.Until(t, "the room to close the late writer without storing its edit", func() (string, bool) {
		moved := storedHead(t, database, artifactID)
		if moved != head {
			t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue; stored text %q", head, moved, storedMarkdown(t, database, artifactID))
		}
		select {
		case <-alice.Ended:
			return "the socket ended and the stored head stayed unchanged", true
		default:
			return "the socket remains open and the stored head is unchanged", false
		}
	})
	if moved := storedHead(t, database, artifactID); moved != head {
		t.Fatalf("the document moved from update %d to %d: the gate stored a browser's update on a closed issue", head, moved)
	}
	if failed.Load() {
		t.Fatal("the refusal failed the room rather than closing it for its issue")
	}
	waitForRoomGone(t, service, artifactID, "DOC-1", alicesRoom)
	after := readCounters()
	if after.NotifiedIssueCloses != before.NotifiedIssueCloses || after.RecheckedIssueCloses != before.RecheckedIssueCloses {
		t.Fatalf("an issue wake or reread reached the room: before=%+v after=%+v", before, after)
	}
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}

func TestAKeystrokeTakenBeforeTheIssueClosedIsStoredWhenACompactionFoldedTheHistoryItsRoomHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	taskA, serverA := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, "before")
	waitForLandedAppends(t, taskA, artifactID)
	runRoomSync(t, newRoomSync(taskA))
	var failed atomic.Bool
	taskA.beforeFailedEviction = func(string) { failed.Store(true) }
	alice := connectWithScope(t, serverA.URL, artifactID, "alice", "read-write", "before\n")
	head := storedHead(t, database, artifactID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the document's lock: %v", err)
	}
	typeOver(t, alice, "before", "typed before the close")
	storetest.WaitForLockWaiters(t, holder, 1)
	writeIssueClosed(t, taskB.store, "DOC-1", true)
	requireEnds(t, alice, "closing the issue left alice's browser on task A connected")

	foldHistoryPastRoom(t, holder, artifactID, head)
	alicesRoom := taskA.srv.GetDoc(artifactID)
	if alicesRoom == nil {
		t.Fatal("task A's room closed before its append reached the store, so nothing here is tested")
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the document's lock: %v", err)
	}

	waitForRoomGone(t, taskA, artifactID, "DOC-1", alicesRoom)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "typed before the close") {
		t.Fatalf("the keystroke alice typed while the issue was open was dropped: the store holds %q", stored)
	}
	if failed.Load() {
		t.Fatal("the keystroke's append failed task A's room")
	}
}

func TestAnIssueClosedWhileTheListenerWasDownClosesItsRoomsOnTheReconnect(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	setRoomFaults(t, service, roombus.FaultSettings{RereadTicksOff: true})
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	hub := newListenerHub(service)
	up := make(chan struct{})
	var dials atomic.Int32
	dial := hub.Dial
	hub.Dial = func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-up:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	}
	startRoomSync(t, hub, newRoomSync(service))
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	room := service.srv.GetDoc(artifactID)

	storeIssueClosed(t, database, "DOC-1", true)
	close(up)
	requireEnds(t, alice, "the issue closed while the listener was down, and the reconnect left alice's browser connected")
	waitForRoomGone(t, service, artifactID, "DOC-1", room)
	connectWithScope(t, server.URL, artifactID, "alice", "readonly", "before\n")
}
