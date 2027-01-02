//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/docstest"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A settlement whose room a close retires while the settlement holds the document's lock to catch
// that room up to the head, a close that moves no room generation - the idle pass, the close of
// the room at its issue's reopen, a repeated close of a record that already reads closed; the test
// closes the room through ygo (CloseRoom), which moves none - finds the room gone (catchUpGone),
// and no load of the document follows to arm its settlement again: the timer that ran it was its
// only arming. It stops short (errRoomReplaced), its rollback lets the close finish, and its retry
// loads the room at the head and settles both processes' text. It counts as no failure of the
// document, so its room does not fail though two settlements failed before.
func TestASettlementWhoseRoomClosedBeforeItsCatchUpIsArmedAgain(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	pair.leaveTaskABehind(t, 2, bob, "Bob's paragraph.\n")
	versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
	room := pair.taskA.srv.GetDoc(pair.artifactID)
	wait := roomWait(t)
	var closed atomic.Bool
	pair.taskA.afterSettleLock = func(artifactID string) {
		if artifactID != pair.artifactID || !closed.CompareAndSwap(false, true) {
			return
		}
		setSettleFailures(pair.taskA, artifactID, maxSettleFailures-1)
		go func() { _ = pair.taskA.srv.closeRoom(context.Background(), artifactID, true) }()
		if err := testwait.InHelper(t.Name(), "task A's room to close", func() bool { return pair.taskA.srv.GetDoc(artifactID) != room }); err != nil {
			t.Error(err)
		}
	}
	pair.taskA.settle = 20 * time.Millisecond
	pair.taskA.scheduleSettle(pair.artifactID)
	waitFor(t, wait, "the document whose room closed under its settlement's catch-up to settle", func() bool {
		owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
		return err == nil && !owed
	})
	if !closed.Load() {
		t.Fatal("no settlement reached its catch-up holding the document's lock")
	}
	if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions+1 {
		t.Fatalf("latest version = %d after the retried settlement, want %d", now, versions+1)
	}
	if markdown, _ := latestVersionOf(t, pair.database, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") {
		t.Fatalf("the settled version = %q, want it to hold task B's paragraph", markdown)
	}
	if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
		t.Fatalf("task A's room failed: %v", err)
	}
}

// A settlement from a room behind the head keeps its room, catches it up and writes no version
// while this process still has work in flight on it - an open live write, which arms the
// settlement when it ends, or an append the room's persistence has not stored, whose settlement is
// armed again - and once the work is done the document settles both processes' text at the head.
// A shutdown's settlement catches its room up and settles it then and there, since nothing about
// the room is left for the next process.
func TestASettlementFromARoomBehindTheHeadKeepsItsRoomWithWorkInFlightOnIt(t *testing.T) {
	t.Parallel()
	for _, inFlight := range []struct {
		name string
		hold func(t *testing.T, pair processPair) (end func())
	}{
		{"an open live write", func(t *testing.T, pair processPair) func() {
			write, err := pair.taskA.openLiveWrite(context.Background(), &Ledger{}, pair.artifactID)
			if err != nil {
				t.Fatalf("open a live write on task A's room: %v", err)
			}
			return func() { pair.taskA.finishLiveWrite(write) }
		}},
		{"an append its persistence has not stored", func(t *testing.T, pair processPair) func() {
			var once sync.Once
			var state *roomState
			pair.taskA.afterSettleLock = func(room string) {
				once.Do(func() {
					state = pair.taskA.room(room)
					state.durableAppends.Add(1)
				})
			}
			return func() {
				if state == nil {
					t.Fatal("the settlement never reached its gate, so no append was put in flight")
				}
				state.durableAppends.Add(-1)
			}
		}},
		{"a shutdown", func(t *testing.T, pair processPair) func() {
			pair.taskA.shutdownRooms.Store(pair.artifactID, struct{}{})
			testcleanup.Add(t, func() { pair.taskA.shutdownRooms.Delete(pair.artifactID) })
			return nil
		}},
	} {
		t.Run(inFlight.name, func(t *testing.T) {
			pair := newProcessPair(t)
			bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
			pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")
			versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
			room := pair.taskA.srv.GetDoc(pair.artifactID)
			pair.taskA.settle = 20 * time.Millisecond
			end := inFlight.hold(t, pair)

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if pair.taskA.srv.GetDoc(pair.artifactID) != room {
				t.Fatal("the settlement closed task A's room")
			}
			if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
				t.Fatalf("the settlement failed task A's room: %v", err)
			}
			if roomBehind(t, pair.taskA, pair.artifactID) {
				t.Fatal("task A's room is still behind the head after its settlement")
			}
			if end != nil {
				if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions {
					t.Fatalf("task A's settlement wrote version %d with work in flight on its room", now)
				}
				end()
			}
			waitFor(t, 30*time.Second, "the document to settle", func() bool {
				owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
				return err == nil && !owed
			})
			if markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") ||
				cursor != storedHead(t, pair.database, pair.artifactID) {
				t.Fatalf("the settled version = %q at cursor %d, want Bob's paragraph at the head %d",
					markdown, cursor, storedHead(t, pair.database, pair.artifactID))
			}
		})
	}
}

// A write that opens while a settlement runs moves the room's generation, which ends that
// settlement, so the write takes it over and arms it when the write ends - also when the write
// changed nothing, which publishes no update whose observer would arm one. Here the settlement
// meets the write at its gate, on a room behind the head that it catches up there: a settlement
// that handed itself to such a write only when it found the write still open left nothing armed
// for one that had ended, and the document stayed owed until the minute-old resumption came back
// for it. The first row is the control, a write still open; the second is the take-over of a
// settlement already running (settling).
func TestAWriteOpenedWhileASettlementRunsArmsItWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name string
		open func(t *testing.T, pair processPair) (end func())
	}{
		{"still open at the gate (control)", func(t *testing.T, pair processPair) func() {
			write, err := pair.taskA.openLiveWrite(context.Background(), &Ledger{}, pair.artifactID)
			if err != nil {
				t.Errorf("open a live write on task A's room: %v", err)
				return nil
			}
			return func() { pair.taskA.finishLiveWrite(write) }
		}},
		{"ended having changed nothing before the gate", func(t *testing.T, pair processPair) func() {
			write, err := pair.taskA.openLiveWrite(context.Background(), &Ledger{}, pair.artifactID)
			if err != nil {
				t.Errorf("open a live write on task A's room: %v", err)
				return nil
			}
			pair.taskA.finishLiveWrite(write)
			return nil
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			pair := newProcessPair(t)
			pair.leaveTaskABehind(t, 1, model.Actor{Kind: "user", ID: "bob-on-task-b"}, "Bob's paragraph.\n")
			versions := latestVersionNumber(t, pair.taskA, pair.artifactID)
			stale := pair.taskA.srv.GetDoc(pair.artifactID)
			pair.taskA.settle = 20 * time.Millisecond
			var once sync.Once
			var end func()
			pair.taskA.afterSettleLock = func(room string) {
				if room == pair.artifactID {
					once.Do(func() { end = writer.open(t, pair) })
				}
			}

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if end != nil {
				if live := pair.taskA.srv.GetDoc(pair.artifactID); live != stale {
					t.Fatal("the settlement closed task A's room with a write open on it")
				}
				if now := latestVersionNumber(t, pair.taskA, pair.artifactID); now != versions {
					t.Fatalf("task A's settlement wrote version %d with a write open on its room", now)
				}
				end()
			}
			waitFor(t, 30*time.Second, "the settlement the write took over to settle the document", func() bool {
				owed, err := settlementPending(context.Background(), pair.database.Pool, pair.artifactID)
				return err == nil && !owed
			})
			if err := pair.taskA.roomFailure(pair.artifactID); err != nil {
				t.Fatalf("task A's room failed: %v", err)
			}
			markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
			if !strings.Contains(markdown, "Bob's paragraph.") || cursor != storedHead(t, pair.database, pair.artifactID) {
				t.Fatalf("the settled version = %q at cursor %d, want Bob's paragraph at the head %d",
					markdown, cursor, storedHead(t, pair.database, pair.artifactID))
			}
		})
	}
}

// A write that opens as a settlement starts - its timer fired and its callback not yet past the
// generation it compares, or the last browser leaving and settleLastPeer having taken the timer -
// ends that settlement too, and takes it over though no timer is left to stop: a fired timer is
// still registered until its callback returns, and settleLastPeer counts its settlement running
// from the moment it takes the timer. Taking over only the timer it stopped, the write that changed
// nothing armed nothing, and the document stayed owed until the minute-old resumption.
func TestAWriteOpenedAsASettlementStartsArmsItWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, start := range []struct {
		name string
		fire func(t *testing.T, service *Service, artifactID string, browser *docstest.Peer)
	}{
		{"its timer fired", func(t *testing.T, service *Service, artifactID string, _ *docstest.Peer) {
			service.scheduleSettle(artifactID)
		}},
		{"the last browser left", func(t *testing.T, _ *Service, _ string, browser *docstest.Peer) {
			browser.Close()
		}},
	} {
		t.Run(start.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, server.Close)
			browser := connectPeer(t, server.URL, artifactID, "alice")
			waitFor(t, 10*time.Second, "the browser to join the document's room", func() bool {
				return service.srv.GetDoc(artifactID) != nil
			})
			editLiveTree(t, service, artifactID, replaceRun("before", "after"))
			waitForLandedAppends(t, service, artifactID)
			if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || !owed {
				t.Fatalf("the document owes a settlement = %v (%v), want true", owed, err)
			}
			versions := latestVersionNumber(t, service, artifactID)

			var once sync.Once
			service.beforeSettleStart = func(room string) {
				if room != artifactID {
					return
				}
				once.Do(func() {
					write, err := service.openLiveWrite(context.Background(), &Ledger{}, artifactID)
					if err != nil {
						t.Errorf("open a live write as the settlement starts: %v", err)
						return
					}
					service.finishLiveWrite(write)
				})
			}
			service.settle = 20 * time.Millisecond
			state := service.room(artifactID)
			state.mu.Lock()
			armed := service.isSettleTimerArmed(state.settle)
			state.mu.Unlock()
			if !armed {
				t.Fatal("the edit armed no settlement, so no settlement starts for a write to take over")
			}

			start.fire(t, service, artifactID, browser)
			waitFor(t, 10*time.Second, "the settlement the write took over to settle the document", func() bool {
				owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
				return err == nil && !owed
			})
			if now := latestVersionNumber(t, service, artifactID); now != versions+1 {
				t.Fatalf("the document's latest version is %d, want %d: one settlement of the edit", now, versions+1)
			}
		})
	}
}

// A browser's append raises the document's head when it commits, and the lock it held passes on
// at that commit, so the next holder takes it while the batch is still recording what it stored:
// its run stands in flight on the room's cursor until the commit has answered and its state is
// held until the run is marked (appendRoomTx). A write that read the cursor and the head there
// without waiting would read a healthy room as one another process left behind, and fork from
// the stored document rather than from the room (forkLive). The store of a room still writing
// holds less than that room - what its persistence worker has not appended yet - and takes what
// it does hold in the order the room's update observers fired, not the order the room applied
// them (consumeUpdateClass), so a write that forks it can read a state the document never held:
// an update whose deletes landed without the inserts they replaced leaves a tree with no block in
// it at all, which every write starting from it refuses (ErrDocOutsideSchema). That is the
// intermittent failure of TestTheUpdateObserverNeverRendersAWriteHalfWay. Here the room holds a
// second browser edit the store has not taken, so a fork of the store is one the write can see is
// not the whole document.
func TestAWriteDoesNotForkFromTheStoreInsideAnAppendsCursorWindow(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	window := holdBatchWindow(t, service, artifactID)

	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Alpha paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's first edit: %v", err)
	}
	testwait.Receive(t, "the browser's batch to read its run", window.measured)
	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Bravo paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's second edit: %v", err)
	}

	var cold bool
	var forked string
	written := make(chan error, 1)
	go func() {
		written <- joinedWrite(service, func(ctx context.Context) error {
			if err := service.ProjectMark(ctx, artifactID, "mark-in-the-window", MarkRecord{
				Kind: "comment", By: "user:bob", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
			}, model.Actor{Kind: "user", ID: "bob"}); err != nil {
				return err
			}
			write := joinedLiveWrite(ctx, artifactID)
			cold = write.cold
			tree, err := treeOf(write.fork)
			if err != nil {
				return err
			}
			forked, err = documentMarkdown(tree)
			return err
		})
	}()
	waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", written)
	window.releaseMeasure()
	testwait.Receive(t, "the browser's batch to commit", window.committed)
	waitForResolutionWaiters(t, service, artifactID, 1, written)
	window.releaseCommit()
	if err := <-written; err != nil {
		t.Fatalf("a mark projection made inside the window: %v", err)
	}
	if cold {
		t.Error("the write forked the stored document while its room held every update the store did")
	}
	if !strings.Contains(forked, "Bravo paragraph.") {
		t.Errorf("the write forked %q, want it to hold the paragraph only its room held", forked)
	}
}

// A read made inside an append's cursor window waits on the room's state while the batch's commit
// holds it, and answers once the batch has let it go, with the room's own keystroke. The window is
// the same one a write must not fork the store in (the test above): the batch has committed, so
// the head has risen, and it holds the room's state and its run in flight from before its commit
// until it has recorded what it stored (appendRoomTx). The store at that head holds less than the
// room - the keystroke the room took while the append was committing has not been appended yet -
// so a read that took the stored document alone would answer without text the room has already
// sent the browser that typed it.
//
// Both reads take the room's state before they read the room (awaitRoomRecovery, from
// heldDocument for the text and from the room's Apply for the tree, allowInjectOf). The window is
// let go only once each read's own goroutine is blocked on that lock and has not answered; the
// reads then read the room once its run has landed. A read that answered inside the window would
// have read a room behind the head, and held the keystroke only through the merge of what only the
// room holds into the stored document (treeBehindHeadWithin). Once the room's appends have landed the
// stored document holds both paragraphs by itself.
func TestAReadInsideAnAppendsCursorWindowHoldsTheRoomsKeystroke(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	window := holdBatchWindow(t, service, artifactID)

	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Alpha paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's first edit: %v", err)
	}
	testwait.Receive(t, "the browser's batch to read its run", window.measured)
	if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Bravo paragraph.\n"), make(chan struct{})); err != nil {
		t.Fatalf("the browser's second edit: %v", err)
	}
	window.releaseMeasure()
	testwait.Receive(t, "the browser's batch to commit", window.committed)
	if !roomBehind(t, service, artifactID) {
		t.Fatal("the room stands at the head inside its own append's cursor window, so nothing here is tested")
	}
	if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "Bravo paragraph.") {
		t.Fatalf("the stored document = %q, want it without the keystroke the room took inside the window", stored)
	}

	var text string
	reads := []*windowRead{
		{name: "the text", started: make(chan uint64, 1), answered: make(chan error, 1)},
		{name: "the block of the room's keystroke", started: make(chan uint64, 1), answered: make(chan error, 1)},
	}
	go func() {
		reads[0].started <- goroutinetest.ID()
		var err error
		text, err = service.Text(context.Background(), artifactID)
		reads[0].answered <- err
	}()
	go func() {
		reads[1].started <- goroutinetest.ID()
		_, err := quoteBlock(context.Background(), service, artifactID, "Bravo paragraph.")
		reads[1].answered <- err
	}()
	for _, read := range reads {
		id := testwait.Receive(t, "the goroutine of the read of "+read.name+" to start", read.started)
		testwait.Until(t, "the read of "+read.name+" to wait on the room's state the batch holds across its commit", func() (string, bool) {
			read.requireUnanswered(t)
			return waitsOnRoomState(id)
		})
	}
	for _, read := range reads {
		read.requireUnanswered(t)
	}
	window.releaseCommit()
	for _, read := range reads {
		if err := testwait.Receive(t, "the read of "+read.name+" made inside the window to answer", read.answered); err != nil {
			t.Fatalf("the read of %s made inside the window: %v; want the room's own keystroke", read.name, err)
		}
	}
	for _, want := range []string{"Alpha paragraph.", "Bravo paragraph."} {
		if !strings.Contains(text, want) {
			t.Fatalf("a read inside the window = %q, want the room's own %q", text, want)
		}
	}

	waitForLandedAppends(t, service, artifactID)
	if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, "Bravo paragraph.") {
		t.Fatalf("a read once the room's appends landed = %q, %v; want both paragraphs", text, err)
	}
}

// A browser's append admitted on a history a compaction folded past its room's cursor
// (storedHistoryHolds) lands at the head, past a gap the cursor can never fill: no row at or below
// it is left for a catch-up to read. Left open, the room would send every later keystroke down that
// path again - the whole stored document decoded under the document's lock for each - until a
// notification or a settlement found the history replaced and closed it, which can take tens of
// seconds while the listener redials. So the room is closed once that append is stored, with no
// room sync running here, and the browser's next keystroke reaches a room loaded at the head. That
// decoding takes longer here than a transaction may sit idle, and the keystroke is stored all the same.
func TestARoomIsReloadedOnceAKeystrokeLandsOnAHistoryACompactionFolded(t *testing.T) {
	t.Parallel()
	const idleBound = 2 * time.Second
	ctx := context.Background()
	plain := storetest.Open(t)
	gate := storetest.NewStatementGate()
	database := storetest.Reopened(t, plain, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = gate
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.FormatInt(idleBound.Milliseconds(), 10)
	})
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no seam for the folded-history path", service.persistence)
	}
	var held atomic.Int32
	appends.storedHistoryHeld = func(room string) {
		if room == artifactID {
			held.Add(1)
		}
	}
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	head := storedHead(t, database, artifactID)
	room := service.srv.GetDoc(artifactID)

	holder, err := plain.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the document's lock: %v", err)
	}
	typeOver(t, alice, "before", "first keystroke")
	storetest.WaitForLockWaiters(t, holder, 1)
	foldHistoryPastRoom(t, holder, artifactID, head)
	reading, decoded := make(chan struct{}), make(chan struct{})
	decode := sync.OnceFunc(func() { close(decoded) })
	testcleanup.Add(t, decode)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, readsStoredUpdates)
	}, func(context.Context, *pgx.Conn) {
		close(reading)
		<-decoded
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the document's lock: %v", err)
	}
	testwait.Receive(t, "the append to read the stored document", reading)
	testwait.Span(t, 2*idleBound, "the wait is the decoding that the append's transaction sits idle for")
	decode()
	waitFor(t, roomWait(t), "alice's first keystroke to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "first keystroke")
	})
	if got := held.Load(); got != 1 {
		t.Fatalf("%d appends were admitted on the folded history, want alice's first keystroke's alone", got)
	}

	waitFor(t, roomWait(t), "the room whose history was folded under it to be closed", func() bool {
		return service.srv.GetDoc(artifactID) != room
	})
	requireEnds(t, alice, "the room whose history was folded under it left alice's browser connected")
	alice = connectWithScope(t, server.URL, artifactID, "alice", "read-write", "first keystroke\n")
	waitFor(t, roomWait(t), "the reloaded room to stand at the document's stored head", func() bool {
		return !roomBehind(t, service, artifactID)
	})
	typeOver(t, alice, "first keystroke", "second keystroke")
	waitFor(t, roomWait(t), "alice's second keystroke to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "second keystroke")
	})
	if got := held.Load(); got != 1 {
		t.Fatalf("%d appends were admitted on the folded history, want alice's first keystroke's alone: the second went that way too", got)
	}
}

// A browser edit a room behind the head takes is not listed on a version that room's process names
// while the edit is in flight: the version is rendered from the stored document, which does not
// hold the edit, so it lists none of the room's in-flight credits, and the edit's append, which
// the gate admits from the room behind the head, records its author for the next version. Listed
// from the room's in-flight credits, alice was listed on that version and again on the one holding
// her stored edit.
func TestAnEditInFlightOnARoomBehindTheHeadIsListedOnlyOnceItIsStored(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	room := pair.taskA.srv.GetDoc(pair.artifactID)
	peer, update := peerEdit(t, room, appendBlocks(t, "Alice's paragraph.\n"))
	pair.taskA.addConnection(pair.artifactID, 2, alice)
	release := holdObserver(t, pair.taskA, pair.artifactID, &pair.taskA.afterCreditUpdate, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
	inFlight := commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "versioner-a"})
	release()
	pair.taskA.removeConnection(pair.artifactID, 2)
	if slices.Contains(inFlight.Authors, alice) {
		t.Fatalf("the version named while alice's edit was in flight lists %+v, want no alice: the version does not hold her edit", inFlight.Authors)
	}
	if markdown, _ := latestVersionOf(t, pair.database, pair.artifactID); !strings.Contains(markdown, "Bob's paragraph.") || strings.Contains(markdown, "Alice's paragraph.") {
		t.Fatalf("the version named while alice's edit was in flight = %q, want Bob's paragraph and not Alice's", markdown)
	}

	resendUntilStored(t, pair.taskA, pair.artifactID, 2, alice, peer)
	commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "sweeper-a"})
	for _, author := range []model.Actor{alice, bob} {
		if listed := countVersionAuthor(t, pair.database, pair.artifactID, author); listed != 1 {
			t.Errorf("%s is listed on %d versions, want exactly one", author.ID, listed)
		}
	}
	if owed := pendingAuthorRows(t, pair.database, pair.artifactID); len(owed) != 0 {
		t.Errorf("pending authors after the last version = %+v, want none", owed)
	}
}

// A transaction whose own write takes the cold path, because the document was closed at its load and
// its room, opened since, is behind the head, lists none
// of that room's in-flight credits on the version it writes: the version is rendered from the
// stored document and the transaction's write, neither of which holds the in-flight edit, and that
// edit's append, admitted from the room behind the head, records its author for the next version.
// Listed from the room's in-flight credits, alice was listed on the transaction's version and again
// on the one holding her stored edit.
func TestAColdWritesVersionListsNoneOfItsRoomsEditsInFlight(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	loaded := loadBeforeLock(context.Background(), t, pair.taskA, pair.artifactID)
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")

	room := pair.taskA.srv.GetDoc(pair.artifactID)
	peer, update := peerEdit(t, room, appendBlocks(t, "Alice's paragraph.\n"))
	pair.taskA.addConnection(pair.artifactID, 2, alice)
	release := holdObserver(t, pair.taskA, pair.artifactID, &pair.taskA.afterCreditUpdate, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
	writeThroughLedgerIn(loaded, t, pair.taskA, pair.artifactID, agent, "Agent's paragraph.\n", withNamedVersion)
	release()
	pair.taskA.removeConnection(pair.artifactID, 2)
	markdown, cursor := latestVersionOf(t, pair.database, pair.artifactID)
	if !strings.Contains(markdown, "Bob's paragraph.") || !strings.Contains(markdown, "Agent's paragraph.") || strings.Contains(markdown, "Alice's paragraph.") {
		t.Fatalf("the cold write's version = %q, want Bob's and the agent's paragraphs and not Alice's", markdown)
	}
	if head := storedHead(t, pair.database, pair.artifactID); cursor > head {
		t.Fatalf("the cold write's version records update cursor %d, past the head %d", cursor, head)
	}
	if authors := latestVersionAuthors(t, pair.taskA, pair.artifactID); slices.Contains(authors, alice) || !slices.Contains(authors, agent) || !slices.Contains(authors, bob) {
		t.Fatalf("the cold write's version lists %+v, want %s and %s and no %s", authors, agent.ID, bob.ID, alice.ID)
	}

	resendUntilStored(t, pair.taskA, pair.artifactID, 2, alice, peer)
	commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "sweeper-a"})
	for _, author := range []model.Actor{alice, bob} {
		if listed := countVersionAuthor(t, pair.database, pair.artifactID, author); listed != 1 {
			t.Errorf("%s is listed on %d versions, want exactly one", author.ID, listed)
		}
	}
	if owed := pendingAuthorRows(t, pair.database, pair.artifactID); len(owed) != 0 {
		t.Errorf("pending authors after the last version = %+v, want none", owed)
	}
}

// A settlement superseded after it wrote its repair commits that repair alone, on its own path,
// and the room takes that version in there too.
func TestARoomWritesAgainAfterASupersededSettlementAppendsItsRepair(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "A paragraph with no block id."))
	superseded := false
	service.afterSettleRead = func(room string) {
		if room != artifactID || superseded {
			return
		}
		superseded = true
		state := service.lockState(room)
		state.roomGeneration = service.nextRoomGeneration()
		service.unlockState(room, state)
	}
	versions := latestVersionNumber(t, service, artifactID)
	before := storedHead(t, service.store, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleRead = nil
	if !superseded {
		t.Fatal("the settlement never reached the window its supersession was arranged in")
	}
	if head := storedHead(t, service.store, artifactID); head <= before {
		t.Fatalf("the document's head is %d after the superseded settlement, want one past %d: it appended no repair", head, before)
	}
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Fatalf("the superseded settlement wrote version %d, want none past %d", now, versions)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room stands behind the head after its own superseded settlement's repair")
	}
	requireRoomStillWrites(t, service, artifactID, 1)
}

// A cold write is outside the gate: it holds no room, so nothing says the document it was made
// on is behind the head. A browser that opens the document behind the write's store read and
// types reaches a room the write did not read; the browser's append waits on the advisory lock the
// write holds from its read, so the head cannot move under the write, and the write's own append
// lands, then the browser's - its update is a Yjs update, which commutes with the browser's, and
// the room that holds the document after the publish holds both edits. Gated on that room, the
// write would answer 503 for a conflict Yjs resolves (coldFork, appendingCursor).
func TestAColdWriteAppendsUnderABrowserThatOpenedBehindItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	closeDocumentRoom(t, service, artifactID)
	read := storedHead(t, service.store, artifactID)

	opened := false
	service.afterForkRead = func(room string) {
		if room != artifactID || opened || service.srv.GetDoc(artifactID) != nil {
			return
		}
		opened = true
		editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"},
			appendBlocks(t, "Alice's paragraph.\n"))
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("a cold write under a browser that opened behind its read: %v", err)
	}
	if !opened {
		t.Fatal("the write never read the store, so no browser opened behind it")
	}
	waitForLandedAppends(t, service, artifactID)
	if head := storedHead(t, service.store, artifactID); head <= read+1 {
		t.Fatalf("the document's head is %d, want it past %d: the write's append and the browser's", head, read+1)
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, want := range []string{"Alice's paragraph.", "Agent's paragraph."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document after the cold write = %q, want it to hold %q", stored, want)
		}
	}
}

// A browser's append waits on the document's advisory lock while a transaction of this process
// writes the same document, and takes that lock the instant the commit drops it. The commit
// records its versions on the room's cursor before it commits (takeRoomCursors), so the append
// finds a cursor at the head that commit wrote, is stored, and leaves the room at the head.
// Recorded after the commit instead, they left the room one version behind the head it reads under
// that lock, and the room's derived writes were refused until something took that version in.
func TestABrowserAppendQueuedBehindThisProcessesWriteIsNotRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	appended := false
	service.afterLiveCommit = func(room string) {
		if room != artifactID || appended {
			return
		}
		appended = true
		requireRoomStillWrites(t, service, artifactID, 1)
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
	}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
		t.Fatalf("an agent's edit into the resident room: %v", err)
	}
	if !appended {
		t.Fatal("nothing appended between the write's commit and its publish, so nothing here is tested")
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, want := range []string{"Agent's paragraph.", "Writing again as peer 1."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the stored document = %q, want it to hold %q", stored, want)
		}
	}
}

// A room that loaded while a repair commits would hold none of the repair and stand behind the head.
// The settlement holds its room open until its commit, so a failed room's eviction, and every load
// behind it, waits for the repair.
func TestAFailedRoomsEvictionWaitsForTheStampsCommitAndReloadsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	alignLatestVersionWithUpdates(t, service, artifactID)

	var read int64
	failed := false
	recovered := make(chan error, 1)
	service.beforeSettleCommit = onFirst(artifactID, func() {
		failed = true
		read = storedHead(t, service.store, artifactID)
		service.failRoom(artifactID, errors.New("test: the stamped room failed under the settlement"))
		go func() { recovered <- service.awaitRoomRecovery(context.Background(), artifactID) }()
		gate := service.srv.acquireGate(artifactID)
		defer service.srv.releaseGate(artifactID, gate)
		if err := testwait.InHelper(t.Name(), "the failed room's eviction to wait for the room's gate", func() bool {
			if !gate.TryAcquire(1) {
				return true
			}
			gate.Release(1)
			return false
		}); err != nil {
			t.Error(err)
			return
		}
		select {
		case err := <-recovered:
			t.Errorf("the failed room was evicted before the stamp had committed: %v", err)
		default:
		}
	})
	settleNow(service, artifactID)
	if !failed {
		t.Fatal("the settlement never reached its commit")
	}

	if err := testwait.Receive(t, "the failed room's eviction once the stamp had committed", recovered); err != nil {
		t.Fatalf("evict the room the settlement stamped: %v", err)
	}
	head := storedHead(t, service.store, artifactID)
	if head != read+1 {
		t.Fatalf("the document's head is %d after the stamp, want %d: the stamped room read %d", head, read+1, read)
	}

	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("reload the room the stamp's commit released: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
		t.Fatalf("the reloaded room holds %d unstamped block(s), want the stamp the settlement stored", repairs)
	}
	if roomBehind(t, service, artifactID) {
		t.Fatal("the room that loaded once the stamp had committed stands behind the head")
	}
	requireRoomStillWrites(t, service, artifactID, 1)
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, "Writing again as peer 1.") {
		t.Fatalf("the stored document = %q, want it to hold the reloaded room's edit", stored)
	}
}
