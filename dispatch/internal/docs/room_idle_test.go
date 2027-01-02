//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func newIdleClockService(t *testing.T, database *store.Store) (*Service, *clocktest.Fake) {
	t.Helper()
	idle := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	deps.RoomIdleClock = idle
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
		if armed := idle.Armed(); len(armed) != 0 {
			t.Errorf("a pass is armed for %v once the server has stopped, want none", armed)
		}
	})
	return service, idle
}

func openByRead(t *testing.T, service *Service, artifactID string) *crdt.Doc {
	t.Helper()
	if _, err := service.currentToken(context.Background(), artifactID); err != nil {
		t.Fatalf("read document %s: %v", artifactID, err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatalf("the read did not open document %s, so nothing here is tested", artifactID)
	}
	return live
}

func requireOpen(t *testing.T, service *Service, artifactID, when string) {
	t.Helper()
	if !service.roomHeld(artifactID) {
		t.Fatalf("the document is closed %s, want it open", when)
	}
}

func requireClosed(t *testing.T, service *Service, artifactID, when string) {
	t.Helper()
	if service.roomHeld(artifactID) {
		t.Fatalf("the document is open %s, want it closed", when)
	}
}

func TestAnUnusedDocumentClosesAMinuteAfterItsLastUse(t *testing.T) {
	t.Parallel()
	t.Run("without a page", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		id := createDocuments(t, database, 1)[0]
		service, idle := newIdleClockService(t, database)
		openByRead(t, service, id)
		idle.Advance(59 * time.Second)
		requireOpen(t, service, id, "59 s after its load")
		err := service.srv.Apply(context.Background(), id, func(*crdt.Doc, func(func(*crdt.Transaction))) {})
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			t.Fatalf("use the document: %v", err)
		}
		idle.Advance(59 * time.Second)
		requireOpen(t, service, id, "59 s after its last use")
		idle.Advance(32 * time.Second)
		requireClosed(t, service, id, "91 s after its last use")
		if armed := idle.Armed(); len(armed) != 0 {
			t.Fatalf("a pass is armed for %v with no document open, want none", armed)
		}
	})
	t.Run("with a page", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		id := createDocuments(t, database, 1)[0]
		service, idle := newIdleClockService(t, database)
		server := newTestServer(t, service)
		page := connectWithScope(t, server.URL, id, "alice", "read-write", "Room cap probe.\n")
		idle.Advance(10 * time.Minute)
		requireOpen(t, service, id, "with a page on it for 10 minutes")
		page.Close()
		awaitIdle(t, service, id)
		idle.Advance(59 * time.Second)
		requireOpen(t, service, id, "59 s after its page left")
		idle.Advance(31 * time.Second)
		requireClosed(t, service, id, "90 s after its page left")
	})
}

func awaitIdle(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	testwait.Eventually(t, "the last user of the document to leave it", func() bool {
		service.roomSlots.mu.Lock()
		sockets := service.roomSlots.rooms[artifactID].sockets
		service.roomSlots.mu.Unlock()
		state := service.lockExistingState(artifactID)
		if state == nil {
			return false
		}
		defer service.unlockState(artifactID, state)
		return sockets == 0 && state.idleLocked()
	})
}

func TestAnUnusedDocumentThatOwesASaveStillCloses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, idle := newIdleClockService(t, database)
	appendAs(t, service, id, model.Actor{Kind: "user", ID: "alice"})
	openByRead(t, service, id)
	if owed, err := settlementPending(context.Background(), database.Pool, id); err != nil || !owed {
		t.Fatalf("the document owes a save: %t (%v), want true, or nothing here is tested", owed, err)
	}
	state := service.lockExistingState(id)
	unused := service.unusedLocked(state)
	service.unlockState(id, state)
	if unused {
		t.Fatal("the open document waits for no save, so nothing here is tested")
	}
	idle.Advance(90 * time.Second)
	requireClosed(t, service, id, "90 s after its last use, with its save owed")
	if owed, err := settlementPending(context.Background(), database.Pool, id); err != nil || !owed {
		t.Fatalf("the document owes its save after the close: %t (%v), want true", owed, err)
	}
}

func TestAnUnusedDocumentWithParkedBytesStoresThemAndCloses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, idle := newIdleClockService(t, database)
	live := openByRead(t, service, id)
	head := storedHead(t, database, id)
	if err := crdt.ApplyUpdateV1(live, parkedUpdate(431), "peer"); err != nil {
		t.Fatalf("apply the update whose predecessor is absent: %v", err)
	}
	state := service.lockExistingState(id)
	parked := len(state.parked)
	service.unlockState(id, state)
	if parked != 1 {
		t.Fatalf("%d updates wait to be stored, want the page's one, or nothing here is tested", parked)
	}
	idle.Advance(time.Minute)
	testwait.Returns(t, "the store of the waiting bytes to end", service.parkedAppends.Wait)
	if after := storedHead(t, database, id); after != head+1 {
		t.Fatalf("the stored head is %d after the pass, want %d: nothing stored the waiting bytes", after, head+1)
	}
	idle.Advance(30 * time.Second)
	requireClosed(t, service, id, "a pass after its waiting bytes were stored")
}

func TestAStoppingServerClosesNoIdleDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, idle := newIdleClockService(t, database)
	openByRead(t, service, id)
	if armed := idle.Armed(); len(armed) != 1 {
		t.Fatalf("%d passes are armed with a document open, want one", len(armed))
	}
	service.stopAccepting()
	if armed := idle.Armed(); len(armed) != 0 {
		t.Fatalf("a pass is armed for %v once the server stops, want none", armed)
	}
	service.closeIdleRooms(idle.Now().Add(time.Hour))
	requireOpen(t, service, id, "after a pass of a server that stops")
}

func TestAnUnusedDocumentWhoseGateIsTakenHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := createDocuments(t, database, 2)
	service, idle := newIdleClockService(t, database)
	held, other := ids[0], ids[1]
	openByRead(t, service, held)
	openByRead(t, service, other)
	gate := service.srv.acquireGate(held)
	if !gate.TryAcquire(wholeCloseGate) {
		t.Fatal("another close holds the document's gate, so the test cannot take it")
	}
	var once sync.Once
	free := func() {
		once.Do(func() {
			gate.Release(wholeCloseGate)
			service.srv.releaseGate(held, gate)
		})
	}
	testcleanup.Add(t, free)
	idle.Advance(90 * time.Second)
	requireOpen(t, service, held, "while its gate is taken")
	requireClosed(t, service, other, "though the gate of another document is taken")
	free()
	idle.Advance(30 * time.Second)
	requireClosed(t, service, held, "a pass after its gate came free")
}

func TestACloseThatWaitsForAnotherEndsWithItsCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	live := openByRead(t, service, id)
	unused := func(state *roomState, _ *crdt.Doc) bool { return service.unusedLocked(state) }

	inside, leave := make(chan struct{}), make(chan struct{})
	letReader := sync.OnceFunc(func() { close(leave) })
	testcleanup.Add(t, letReader)
	reader := make(chan error, 1)
	go func() {
		reader <- service.srv.Server.Apply(context.Background(), id, func(*crdt.Doc, func(func(*crdt.Transaction))) {
			close(inside)
			<-leave
		})
	}()
	testwait.Receive(t, "the reader to be inside the document", inside)

	declined, end := make(chan struct{}), make(chan struct{})
	letFirst := sync.OnceFunc(func() { close(end) })
	testcleanup.Add(t, letFirst)
	hasDeclined := sync.OnceFunc(func() { close(declined) })
	service.afterRetireLeft = func(string) {
		hasDeclined()
		<-end
	}
	waiting := make(chan struct{}, 1)
	service.awaitingRetirement = func(string) { signal(waiting) }
	first := make(chan error, 1)
	go func() {
		_, err := service.retireRoom(withRoomClose(context.Background()), id, unused, retireOptions{})
		first <- err
	}()
	testwait.Receive(t, "the first close to hold the document's record", declined)

	ctx, cancel := context.WithCancel(withRoomClose(context.Background()))
	defer cancel()
	type answer struct {
		closed bool
		err    error
	}
	second := make(chan answer, 1)
	go func() {
		closed, err := service.retireRoom(ctx, id, unused, retireOptions{})
		second <- answer{closed, err}
	}()
	testwait.Receive(t, "the second close to wait for the first", waiting)
	cancel()
	if got := testwait.Receive(t, "the second close to end with its caller", second); got.closed || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the second close answered closed=%t (%v), want an open document and %v", got.closed, got.err, context.Canceled)
	}
	if service.srv.GetDoc(id) != live {
		t.Fatal("the second close took the document away though its caller had gone")
	}
	letFirst()
	if err := testwait.Receive(t, "the first close to end", first); err != nil {
		t.Fatalf("the first close: %v", err)
	}
	letReader()
	if err := testwait.Receive(t, "the reader to leave", reader); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("hold the document open: %v", err)
	}
}

func TestNoCloseTakesADocumentFromAWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	live := openByRead(t, service, id)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, insertAtEnd("An edit."), editingAgent, nil); err != nil {
			return err
		}
		closed, err := service.retireRoom(withRoomClose(context.Background()), id, func(*roomState, *crdt.Doc) bool { return true }, retireOptions{tryGate: true})
		if closed || service.srv.GetDoc(id) != live {
			t.Error("a close whose caller allows it took the document from the write")
		}
		return err
	}); err != nil {
		t.Fatalf("edit the document beside a close: %v", err)
	}
}

func TestAStopLeavesTheRowsOfADocumentWhoseTimeHasEnded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, idle := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	state := service.lockState(id)
	state.keptUntil = idle.Now().Add(-time.Second)
	service.unlockState(id, state)
	service.shutdownRooms.Store(id, struct{}{})
	_, leavesRows := service.readForCompaction(id)
	service.shutdownRooms.Delete(id)
	if !leavesRows {
		t.Error("a stop folds the rows of a document whose 30 minutes have just ended, want it to leave them")
	}
}

func TestKeptRoomsLeavesOutADocumentThatWaitsForItsSave(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	if kept := service.RoomFigures().KeptRooms; kept != 0 {
		t.Errorf("kept_rooms is %d while the edit's save is due, want 0", kept)
	}
	service.settleLastPeer(context.Background(), id)
	if kept := service.RoomFigures().KeptRooms; kept != 1 {
		t.Errorf("kept_rooms is %d after the save, want 1", kept)
	}
}
