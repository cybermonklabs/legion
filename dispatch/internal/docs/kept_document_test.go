//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/docstest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

var editingAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func TestAPersonsEditDoesNotKeepItsDocumentOpen(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]struct {
		run   func(t *testing.T, service *Service, artifactID string)
		keeps bool
	}{
		"a person's edit": {run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			appendAs(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
		}},
		"an agent's comment": {run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: uuid.NewString(), By: editingAgent}, "cap probe", nil)
				return err
			}); err != nil {
				t.Fatalf("comment on the document: %v", err)
			}
		}},
		"an agent's edit": {keeps: true, run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			appendAs(t, service, artifactID, editingAgent)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			id := createDocuments(t, database, 1)[0]
			service, idle := newIdleClockService(t, database)
			openByRead(t, service, id)
			head := storedHead(t, database, id)
			write.run(t, service, id)
			awaitIdle(t, service, id)
			if after := storedHead(t, database, id); after == head {
				t.Fatalf("the write stored nothing after version %d, so nothing here is tested", head)
			}
			idle.Advance(90 * time.Second)
			if !write.keeps {
				requireClosed(t, service, id, "90 s after the write")
				return
			}
			requireOpen(t, service, id, "90 s after the write")
			idle.Advance(27 * time.Minute)
			requireOpen(t, service, id, "28.5 minutes after the write")
			idle.Advance(2 * time.Minute)
			requireClosed(t, service, id, "30.5 minutes after the write")
		})
	}
}

func TestASaveThatOpensItsDocumentGivesItNoNewMinutes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, idle := newIdleClockService(t, database)
	appendAs(t, service, id, editingAgent)
	requireClosed(t, service, id, "after the edit of a closed document")
	idle.Advance(10 * time.Minute)
	settleCurrentGeneration(t, service, id)
	requireOpen(t, service, id, "after its save")
	idle.Advance(19 * time.Minute)
	requireOpen(t, service, id, "29 minutes after the edit")
	idle.Advance(2 * time.Minute)
	requireClosed(t, service, id, "31 minutes after the edit")
}

func TestADocumentThatFailsStaysOpenForTheRestOfItsTime(t *testing.T) {
	t.Parallel()
	for name, beforeItsPublish := range map[string]bool{
		"after the edit": false,
		"between the edit's commit and its publish": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const page = 7
			database := storetest.Open(t)
			id := createDocuments(t, database, 1)[0]
			service, idle := newIdleClockService(t, database)
			openByRead(t, service, id)
			service.addConnection(id, page, model.Actor{Kind: "user", ID: "bob"})
			fails := sync.OnceFunc(func() {
				service.failRoom(id, errors.New("the document failed"))
				testwait.Until(t, "the failed document to close", func() (error, bool) {
					failure := service.roomFailure(id)
					return failure, failure == nil
				})
			})
			if beforeItsPublish {
				service.beforePublish = func(*liveWrite) { fails() }
			}
			appendAs(t, service, id, editingAgent)
			fails()
			openByRead(t, service, id)
			service.removeConnection(id, page)
			idle.Advance(29 * time.Minute)
			requireOpen(t, service, id, "29 minutes after the edit")
			idle.Advance(2 * time.Minute)
			requireClosed(t, service, id, "31 minutes after the edit")
		})
	}
}

func editWithVersion(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, editingAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, artifactID, editingAgent)
		return err
	}); err != nil {
		t.Fatalf("edit document %s: %v", artifactID, err)
	}
}

func requireOwedSave(t *testing.T, service *Service, artifactID string, wantOwed, wantPersons bool) {
	t.Helper()
	owed, _, err := readOwedSettlement(t.Context(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	persons, err := saveOwesPersonsText(t.Context(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if owed != wantOwed || persons != wantPersons {
		t.Fatalf("the document owes a save: %t, of a person's text: %t; want %t and %t, or nothing here is tested", owed, persons, wantOwed, wantPersons)
	}
}

func requireRebuilt(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	corruptStoredHistory(t, service.store, artifactID)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild the document that no longer loads: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != want {
		t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, want)
	}
}

func closesForRebuild(ctx context.Context, service *Service, id string) bool {
	for ctx.Err() == nil {
		if service.closeForRebuild(ctx, service.store.Pool, id, nil) {
			return true
		}
	}
	return false
}

func TestAClosingForARebuildLeavesADocumentWhoseGateIsTaken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	gate := service.srv.acquireGate(id)
	if !gate.TryAcquire(wholeCloseGate) {
		t.Fatal("the gate of the open document is taken")
	}
	var once sync.Once
	free := func() {
		once.Do(func() {
			gate.Release(wholeCloseGate)
			service.srv.releaseGate(id, gate)
		})
	}
	testcleanup.Add(t, free)
	answered := make(chan bool, 1)
	go func() { answered <- service.closeForRebuild(context.Background(), service.store.Pool, id, nil) }()
	if testwait.Receive(t, "the close to answer while the document's gate is taken", answered) {
		t.Fatal("the close answered that the document is closed while its gate was taken")
	}
	requireOpen(t, service, id, "while its gate is taken")
	free()
	if !closesForRebuild(testwait.Context(t), service, id) {
		t.Fatal("the close answered false once the gate was free")
	}
	requireClosed(t, service, id, "after its close for a rebuild")
}

func TestARebuildLeavesAPagesTextThatWaitsForItsSave(t *testing.T) {
	t.Parallel()
	const typed = "Room cap probe.\n\nAn edit.\n\nA page's text.\n"
	typedAndLeft := func(t *testing.T, beside ...string) (service *Service, idle *clocktest.Fake, id string, letSave func()) {
		t.Helper()
		database := storetest.Open(t)
		id = createDocuments(t, database, 1)[0]
		service, idle = newIdleClockService(t, database)
		var fails atomic.Bool
		failed := make(chan struct{}, 1)
		service.afterSettleVersionWrite = func(string) error {
			if !fails.Load() {
				return nil
			}
			signal(failed)
			return errors.New("injected failure after the version write")
		}
		openByRead(t, service, id)
		editWithVersion(t, service, id, "An edit.")
		server := newTestServer(t, service)
		page := connectWithScope(t, server.URL, id, "alice", "read-write", "Room cap probe.\n\nAn edit.\n")
		var others []*docstest.Peer
		for _, login := range beside {
			others = append(others, connectWithScope(t, server.URL, id, login, "read-write", "Room cap probe.\n\nAn edit.\n"))
		}
		editAsBrowser(t, service, id, page, typed)
		fails.Store(true)
		testcleanup.Add(t, func() { fails.Store(false) })
		for _, other := range others {
			other.Close()
		}
		page.Close()
		testwait.Receive(t, "the save that the page's leaving starts to fail", failed)
		awaitIdle(t, service, id)
		requireOwedSave(t, service, id, true, true)
		return service, idle, id, func() { fails.Store(false) }
	}
	refused := func(t *testing.T, service *Service, id string) {
		t.Helper()
		_, _, err := rebuildDocument(t, service, id, nil)
		requireLiveRebuildRefusal(t, err, savedVersion(t, service.store, id), roomOpenHere, askAfterTwoMinutes)
		requireOpen(t, service, id, "after the refused rebuild")
	}
	t.Run("until its save", func(t *testing.T) {
		t.Parallel()
		service, _, id, letSave := typedAndLeft(t)
		refused(t, service, id)
		letSave()
		settleCurrentGeneration(t, service, id)
		requireOwedSave(t, service, id, false, false)
		requireRebuilt(t, service, id, typed)
	})
	t.Run("where two people had the page open", func(t *testing.T) {
		t.Parallel()
		service, _, id, letSave := typedAndLeft(t, "bob")
		if person, err := readLastPerson(t.Context(), service.store.Pool, id); err != nil || person != nil {
			t.Fatalf("the save is owed to %+v (%v), want no one of the two named, or nothing here is tested", person, err)
		}
		refused(t, service, id)
		letSave()
		settleCurrentGeneration(t, service, id)
		requireRebuilt(t, service, id, typed)
	})
	t.Run("in a document that was opened again", func(t *testing.T) {
		t.Parallel()
		first, firstIdle, id, _ := typedAndLeft(t)
		firstIdle.Advance(keptAfterEdit + 2*time.Minute)
		testwait.Eventually(t, "the document to close once no retry of its save is inside", func() bool {
			first.closeIdleRooms(firstIdle.Now())
			return !first.roomHeld(id)
		})

		second, idle := newIdleClockService(t, storetest.SecondProcess(t, first.store))
		openByRead(t, second, id)
		requireOwedSave(t, second, id, true, true)
		editWithVersion(t, second, id, "Another edit.")
		refused(t, second, id)
		idle.Advance(61 * time.Second)
		requireRebuilt(t, second, id, typed+"\nAnother edit.\n")
	})
}

func TestARebuildClosesADocumentWhoseAgentsEditWaitsForItsSave(t *testing.T) {
	t.Parallel()
	t.Run("a person", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		id := createDocuments(t, database, 1)[0]
		service, _ := newIdleClockService(t, database)
		openByRead(t, service, id)
		editWithVersion(t, service, id, "An edit.")
		settleCurrentGeneration(t, service, id)
		editWithVersion(t, service, id, "Another edit.")
		requireOwedSave(t, service, id, true, false)
		requireRebuilt(t, service, id, "Room cap probe.\n\nAn edit.\n\nAnother edit.\n")
	})
	t.Run("a write at the cap on another server", func(t *testing.T) {
		t.Parallel()
		pair := newBusProcessPair(t)
		id := pair.artifactID
		if err := pair.taskA.Evict(testwait.Context(t), id); err != nil {
			t.Fatal(err)
		}
		takeQueryOwner(t, pair.taskB, id)
		openByRead(t, pair.taskB, id)
		editWithVersion(t, pair.taskB, id, "An edit.")
		settleCurrentGeneration(t, pair.taskB, id)
		editWithVersion(t, pair.taskB, id, "Another edit.")
		requireOwedSave(t, pair.taskB, id, true, false)
		if _, err := attemptRebuild(pair.taskA, id, capRebuildEdit, func() {}); err != nil {
			t.Fatalf("rebuild the document that the other server keeps open: %v", err)
		}
		requireClosed(t, pair.taskB, id, "on the server that kept it, after the rebuild")
		const want = "First.\n\nSecond.\n\nAn edit.\n\nAnother edit.\n"
		if text, err := pair.taskB.Text(context.Background(), id); err != nil || text != want {
			t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, want)
		}
	})
}

func TestASaveHoldsItsDocumentOpenOnlyOnceItHasItsLock(t *testing.T) {
	t.Parallel()
	edited := func(t *testing.T) (*Service, string) {
		t.Helper()
		database := storetest.Open(t)
		id := createDocuments(t, database, 1)[0]
		service, _ := newIdleClockService(t, database)
		openByRead(t, service, id)
		editWithVersion(t, service, id, "An edit.")
		return service, id
	}
	lockOwner := func(ctx context.Context, tx pgx.Tx, id string) error {
		_, _, err := lockArtifactOwner(ctx, tx, id)
		return err
	}
	t.Run("a save that waits for the rebuild's lock", func(t *testing.T) {
		t.Parallel()
		service, id := edited(t)
		corruptStoredHistory(t, service.store, id)
		saved := make(chan struct{})
		err := joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			if err := lockOwner(ctx, tx, id); err != nil {
				return err
			}
			go func() {
				defer close(saved)
				settleNow(service, id)
			}()
			storetest.WaitForLockWaiters(t, tx, 1)
			_, _, err := service.RebuildDocument(ctx, id, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
		if err != nil {
			t.Fatalf("rebuild the document whose save waits for the rebuild's lock: %v", err)
		}
		testwait.Receive(t, "the save to end after the rebuild", saved)
		requireStoredAndRead(t, service, id, "Room cap probe.\n\nAn edit.\n")
	})
	t.Run("a save that has its lock", func(t *testing.T) {
		t.Parallel()
		service, id := edited(t)
		saving, resume := make(chan struct{}, 1), make(chan struct{})
		let := sync.OnceFunc(func() { close(resume) })
		testcleanup.Add(t, let)
		service.afterSettleLock = func(string) {
			signal(saving)
			<-resume
		}
		saved := make(chan struct{})
		go func() {
			defer close(saved)
			settleNow(service, id)
		}()
		testwait.Receive(t, "the save to have its lock", saving)
		if service.closeForRebuild(context.Background(), service.store.Pool, id, nil) {
			t.Error("the document closed under a save that has its lock")
		}
		requireOpen(t, service, id, "under a save that has its lock")
		let()
		testwait.Receive(t, "the save to end", saved)
		if !closesForRebuild(testwait.Context(t), service, id) {
			t.Error("the document stays open for the rebuild after its save")
		}
	})
	t.Run("a save that gets its lock while its document closes", func(t *testing.T) {
		t.Parallel()
		service, id := edited(t)
		holder, err := service.store.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		unlock := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
		testcleanup.Add(t, unlock)
		if err := lockOwner(t.Context(), holder, id); err != nil {
			t.Fatal(err)
		}
		waits := make(chan struct{}, 1)
		service.awaitingRetirement = func(string) { signal(waits) }
		saved := make(chan settleOutcome, 1)
		go func() { saved <- settleAtOnce(context.Background(), service, id) }()
		storetest.WaitForLockWaiters(t, holder, 1)
		closing, letClose := holdCloses(t, service)
		closed := make(chan bool, 1)
		go func() { closed <- closesForRebuild(testwait.Context(t), service, id) }()
		testwait.Receive(t, "the document to start its close", closing)
		unlock()
		select {
		case <-waits:
		case outcome := <-saved:
			t.Errorf("the save ended beside the close with %v, want it to wait for the close and start again", outcome.err)
			saved <- outcome
		case <-testwait.Context(t).Done():
			t.Fatal("the save neither ended nor waited for the close")
		}
		letClose()
		if !testwait.Receive(t, "the close to end", closed) {
			t.Error("the document stays open for the rebuild")
		}
		if outcome := testwait.Receive(t, "the save to end after the close", saved); outcome.err != nil {
			t.Errorf("the save after the close = %v, want none", outcome.err)
		}
		if owed, _, err := readOwedSettlement(t.Context(), service.store.Pool, id); err != nil || owed {
			t.Errorf("the document still owes its save: %t (%v)", owed, err)
		}
	})
}

func TestARebuildRefusedBesideAnotherBuildLeavesAKeptDocumentOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	leave := registerProcess(t, database, service.buildCommit+"-next")
	_, _, err := rebuildDocument(t, service, id, nil)
	requireLiveRebuildRefusal(t, err, savedVersion(t, database, id), roomOtherBuild, askAfterDeploy)
	requireOpen(t, service, id, "after the refused rebuild")
	leave()
	requireRebuilt(t, service, id, "Room cap probe.\n\nAn edit.\n")
}

func onTwoServers(t *testing.T, markdown string) (here, there *Service, artifactID string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID = createDocument(t, database, "# First")
	here, _ = newIdleClockService(t, database)
	there, _ = newIdleClockService(t, storetest.SecondProcess(t, database))
	seedServiceText(t, here, artifactID, markdown)
	return here, there, artifactID
}

func applyAfterLoad(loaded context.Context, service *Service, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition) error {
	return joinedWriteContext(loaded, service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, ops, editingAgent, precondition)
		return err
	})
}

func insertAtEnd(markdown string) []model.EditOp {
	return []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}
}

func requireStoredAndRead(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	if stored := storedMarkdown(t, service.store, artifactID); stored != want {
		t.Errorf("the store holds %q, want %q", stored, want)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != want {
		t.Errorf("a read answers %q (%v), want %q as the store holds it", text, err, want)
	}
}

//nolint:paralleltest // CountStoredWorkForTest counts the decodes of the whole process.
func TestAnEditTakesRowsThatLandBetweenItsLoadAndItsLock(t *testing.T) {
	here, there, id := onTwoServers(t, "First.\n\nSecond.\n")
	live := openByRead(t, here, id)
	openByRead(t, there, id)
	head := storedHead(t, here.store, id)

	loaded := loadBeforeLock(context.Background(), t, here, id)
	editWithVersion(t, there, id, "Another server's edit.")
	var landed int64
	if err := here.store.Pool.QueryRow(context.Background(),
		`select sum(octet_length(update)) from doc_updates where artifact_id = $1 and version > $2`, id, head).Scan(&landed); err != nil {
		t.Fatalf("read the bytes of the row that landed after the load: %v", err)
	}
	var decoded atomic.Int64
	stop := CountStoredWorkForTest(func(work StoredWork) {
		if work.Kind == StoredDecode {
			decoded.Add(int64(work.Bytes))
		}
	})
	err := applyAfterLoad(loaded, here, id, insertAtEnd("This edit."), nil)
	stop()
	if err != nil {
		t.Fatalf("the edit after another server's row landed: %v", err)
	}
	if got := decoded.Load(); got != landed {
		t.Errorf("the edit decoded %d bytes under the lock, want the %d of the row that landed after its load and no more", got, landed)
	}
	if here.srv.GetDoc(id) != live {
		t.Error("the edit did not keep the open document that it started from")
	}
	requireStoredAndRead(t, here, id, "First.\n\nSecond.\n\nAnother server's edit.\n\nThis edit.\n")
}

func TestAPageOfAKeptDocumentStartsWithTheTextOfAnotherServer(t *testing.T) {
	t.Parallel()
	here, there, id := onTwoServers(t, "First.\n")
	live := openByRead(t, there, id)
	editWithVersion(t, there, id, "An edit.")
	editWithVersion(t, here, id, "Another server's edit.")
	if !roomBehind(t, there, id) {
		t.Fatal("the kept document holds the other server's edit already, so nothing here is tested")
	}
	admitSocket(t, newTestServer(t, there).URL, id, "a page of the kept document")
	if there.srv.GetDoc(id) != live {
		t.Error("the page closed the kept document")
	}
	const want = "First.\n\nAn edit.\n\nAnother server's edit.\n"
	if text := liveMarkdownOf(t, there, id); text != want {
		t.Errorf("the page starts with %q, want %q", text, want)
	}
}

func TestATableEditIsCheckedAgainstTheRowsOfAnotherServer(t *testing.T) {
	t.Parallel()
	here, there, id := onTwoServers(t, "| Key | Value |\n| --- | --- |\n| commented | row |\n| plain | row |\n")
	comment := uuid.NewString()
	anchored, err := joinedMarkQuote(here, id, MarkSpec{Kind: MarkComment, ID: comment, By: model.Actor{Kind: "user", ID: "alice"}}, "commented", nil)
	if err != nil {
		t.Fatalf("comment on the table's first row: %v", err)
	}
	anchor, err := json.Marshal(model.Anchor{ArtifactID: id, MarkID: comment, Version: 1, Quote: anchored.Quote, BlockID: &anchored.BlockID})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := here.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor, resolved)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'About this row', $2, false)
	`, comment, anchor); err != nil {
		t.Fatalf("store the comment: %v", err)
	}
	table := openByRead(t, here, id)
	openByRead(t, there, id)
	ops := []model.EditOp{{Op: "delete_row", Block: liveTree(t, here, id).Children[0].ID(), Index: []byte("1")}}

	loaded := loadBeforeLock(context.Background(), t, here, id)
	added, err := pmdoc.Parse("| Key | Value |\n| --- | --- |\n| added | row |\n")
	if err != nil {
		t.Fatalf("parse the row that the other server adds: %v", err)
	}
	pmdoc.EnsureBlockIDs(added)
	editAsBrowserPeer(t, there, id, 1, model.Actor{Kind: "user", ID: "bob"}, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children = slices.Insert(tree.Children[0].Children, 1, added.Children[0].Children[1])
		return tree
	})
	waitForLandedAppends(t, there, id)
	if err := applyAfterLoad(loaded, here, id, ops, &model.EditPrecondition{Document: tokenOfStored(t, here.store, id)}); err != nil {
		t.Fatalf("delete the row that the other server added before the commented one: %v", err)
	}
	if here.srv.GetDoc(id) != table {
		t.Error("the edit did not keep the open document that it started from")
	}
	if stored := storedMarkdown(t, here.store, id); strings.Contains(stored, "added") || !strings.Contains(stored, "commented") || !strings.Contains(stored, "plain") {
		t.Errorf("the store holds %q, want the commented row and the plain one", stored)
	}
}

func TestAnEditOfAReplacedDocumentIsNotRefusedAsReloading(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]struct {
		replace func(t *testing.T, here, there *Service, artifactID string)
		find    string
		want    string
	}{
		"rebuilt": {find: "Rebuilt.", want: "This edit.\n", replace: func(t *testing.T, here, _ *Service, artifactID string) {
			t.Helper()
			replaceStoredHistory(t, here.store, artifactID, "Rebuilt.\n")
		}},
		"compacted past what it holds": {find: "First.", want: "This edit.\n\nAnother server's edit.\n", replace: func(t *testing.T, here, there *Service, artifactID string) {
			t.Helper()
			editWithVersion(t, there, artifactID, "Another server's edit.")
			if _, err := NewPgVersioned(there.store).Compact(context.Background(), artifactID, 1); err != nil {
				t.Fatalf("compact the document on the other server: %v", err)
			}
			if low, _ := historyBounds(t, here.store, artifactID); low <= here.cursorOf(here.srv.GetDoc(artifactID)).heldThrough() {
				t.Fatalf("the compaction left version %d first, which the open document holds, so nothing here is tested", low)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			here, there, id := onTwoServers(t, "First.\n")
			live := openByRead(t, here, id)
			replaced.replace(t, here, there, id)
			reserved, asked, letClose := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
			free := sync.OnceFunc(func() { close(letClose) })
			here.afterRoomCloseReserved = func(string) {
				signal(reserved)
				<-letClose
			}
			runCatchUpLane(t, here)
			testcleanup.Add(t, free)

			loaded := loadBeforeLock(context.Background(), t, here, id)
			here.catchUps.lane.push(func(context.Context) { close(asked) })
			select {
			case <-reserved:
			case <-asked:
				free()
			case <-testwait.Context(t).Done():
				t.Fatal("the lane never reached what the test asked of it after the load")
			}
			if err := applyAfterLoad(loaded, here, id, replaceOp(replaced.find, "This edit."), nil); err != nil {
				t.Fatalf("the first try of an edit of a document whose history was replaced: %v", err)
			}
			testwait.Eventually(t, "the document of the old history to close after the edit", func() bool {
				return here.srv.GetDoc(id) != live
			})
			requireStoredAndRead(t, here, id, replaced.want)
		})
	}
}

func TestAnEditAfterAFailedCommitIsStoredAtItsFirstTry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	failed, waits, letClose := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	free := sync.OnceFunc(func() { close(letClose) })
	testcleanup.Add(t, free)
	service.beforeFailedEviction = func(string) {
		signal(failed)
		<-letClose
	}
	service.awaitingRecovery = func(string) { signal(waits) }

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, lostCommitAnswerTx{Tx: tx})
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, id, insertAtEnd("The first edit."), editingAgent, nil); err != nil {
		t.Fatalf("the first edit: %v", err)
	}
	if err := ledger.Commit(ctx); !errors.Is(err, errCommitAnswerLost) {
		t.Fatalf("the first edit's commit = %v, want its lost answer", err)
	}
	testwait.Receive(t, "the document of the failed commit to start its close", failed)

	answered := make(chan error, 1)
	go func() {
		loaded, err := loadEdit(ctx, service, id)
		if err != nil {
			answered <- err
			return
		}
		answered <- applyAfterLoad(loaded, service, id, insertAtEnd("The second edit."), nil)
	}()
	select {
	case <-waits:
		free()
		err = testwait.Receive(t, "the second edit to answer once the failed document closes", answered)
	case err = <-answered:
	case <-testwait.Context(t).Done():
		t.Fatal("the second edit neither waited for the failed document's close nor answered")
	}
	if err != nil {
		t.Fatalf("the first try of the edit after a failed commit: %v", err)
	}
	requireStoredAndRead(t, service, id, "Room cap probe.\n\nThe first edit.\n\nThe second edit.\n")
}

func TestAClientThatLeavesDuringItsEditFailsNoDocument(t *testing.T) {
	t.Parallel()
	const first, want = "First.\n", "First.\n\nAnother server's edit.\n"
	here, there, id := onTwoServers(t, first)
	page := connectWithScope(t, newTestServer(t, here).URL, id, "alice", "read-write", first)
	live := here.srv.GetDoc(id)
	editWithVersion(t, there, id, "Another server's edit.")
	client, leave := context.WithCancel(context.Background())
	defer leave()
	here.catchUps.afterRead = func(string) { leave() }

	_, _ = loadEdit(client, here, id)
	if client.Err() == nil {
		t.Fatal("the edit read no rows of the other server, so nothing here is tested")
	}
	if err := here.roomFailure(id); err != nil || here.srv.GetDoc(id) != live {
		t.Errorf("the document failed (%v) or closed when the client of an edit left", err)
	}
	if err := page.AwaitText(t, peerMarkdown, want); err != nil {
		t.Errorf("the page never read %q: %v", want, err)
	}
}

func TestACatchUpWaitsForNoConnectionOfAWaitingWrite(t *testing.T) {
	t.Parallel()
	here, there, id := onTwoServers(t, "First.\n")
	instance := here.instanceOf(openByRead(t, here, id))
	loaded := loadBeforeLock(context.Background(), t, here, id)
	editWithVersion(t, there, id, "Another server's edit.")

	pool := here.store.Pool
	tx, err := pool.Begin(loaded)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := here.Join(loaded, tx)
	defer ledger.Discard()
	if err := lockDocumentRoom(joined, tx, id); err != nil {
		t.Fatalf("take the document's lock: %v", err)
	}
	for pool.Stat().AcquiredConns() < pool.Config().MaxConns {
		waiting, err := pool.AcquireJudged(context.Background())
		if err != nil {
			t.Fatalf("take the connection of a write that waits for the lock: %v", err)
		}
		testcleanup.Add(t, waiting.Release)
	}
	caughtUp := make(chan struct{})
	go func() {
		defer close(caughtUp)
		here.catchUps.catchUp(context.Background(), id)
	}()
	testwait.Eventually(t, "the signal's catch-up to end, or to hold the document's catch-up lock", func() bool {
		select {
		case <-caughtUp:
			return true
		default:
		}
		if !instance.catchUp.TryAcquire(1) {
			return true
		}
		instance.catchUp.Release(1)
		return false
	})
	committed := make(chan error, 1)
	go func() {
		if _, err := here.ApplyOps(joined, id, insertAtEnd("This edit."), editingAgent, nil); err != nil {
			committed <- err
			return
		}
		committed <- ledger.Commit(loaded)
	}()
	if err := testwait.Receive(t, "the write that has the document's lock to commit", committed); err != nil {
		t.Fatalf("the write that has the document's lock: %v", err)
	}
	testwait.Receive(t, "the signal's catch-up to end", caughtUp)
	if stored := storedMarkdown(t, here.store, id); stored != "First.\n\nAnother server's edit.\n\nThis edit.\n" {
		t.Errorf("the store holds %q, want both servers' edits", stored)
	}
}

type refusedAppendStore struct {
	VersionedStore
	refuses atomic.Bool
}

var errAppendRefused = errors.New("the test refuses this append")

func (s *refusedAppendStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	if s.refuses.Load() {
		return 0, errAppendRefused
	}
	return s.VersionedStore.AppendUpdateTx(ctx, tx, room, update, contentChanged)
}

func TestAFailedOperationWhoseTransactionCommitsLeavesNothingInAKeptDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	appends := &refusedAppendStore{VersionedStore: service.persistence}
	service.persistence = appends
	live := openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	appends.refuses.Store(true)
	if _, err := service.ApplyOps(joined, id, insertAtEnd("Text that no row holds."), editingAgent, nil); !errors.Is(err, errAppendRefused) {
		t.Fatalf("the operation that changes the document and stores nothing = %v, want the refused append", err)
	}
	appends.refuses.Store(false)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction of the failed operation: %v", err)
	}
	const want = "Room cap probe.\n\nAn edit.\n"
	if service.srv.GetDoc(id) != live {
		t.Error("the document was closed, so its text was not tested as it stayed open")
	}
	if text := liveMarkdownOf(t, service, id); text != want {
		t.Errorf("the open document holds %q, want %q as the store does", text, want)
	}
	requireStoredAndRead(t, service, id, want)
	editWithVersion(t, service, id, "The next edit.")
	requireStoredAndRead(t, service, id, want+"\nThe next edit.\n")
}

func TestAKeptDocumentPastTheLimitClosesOnceTheNextEditEnds(t *testing.T) {
	t.Parallel()
	for name, given := range map[string]error{"with its save": nil, "given up": errors.New("the edit is given up")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, server := newTestServiceInstance(t, storetest.Open(t))
			service.srv.RoomIdleTimeout = time.Hour
			service.settle = 5 * time.Millisecond
			keepSilentPagesConnected(service)
			ids := denseDocuments(t, service, 2, 2)
			admitSocket(t, server.URL, ids[0], "the document of a page")
			if err := writeAsAgent(service, ids[1], "The first edit.", atOnce); err != nil {
				t.Fatalf("the edit that keeps the document: %v", err)
			}
			awaitSaved(t, service, ids[1], "The first edit.")
			awaitLimitCloses(t, service)
			live := service.srv.GetDoc(ids[1])
			state := service.lockState(ids[1])
			kept := state.keptAtLocked(service.roomIdleClock.Now())
			service.unlockState(ids[1], state)
			if live == nil || !kept {
				t.Fatalf("the document is open: %t, and kept: %t, want both within the limit, or nothing here is tested", live != nil, kept)
			}

			err := writeAsAgent(service, ids[1], "The next edit.", func() error {
				lowerLimit(service, chargeOf(service, ids[0]))
				awaitLimitCloses(t, service)
				if service.srv.GetDoc(ids[1]) != live {
					t.Error("the process closed the document that the agent writes to")
				}
				return given
			})
			if !errors.Is(err, given) {
				t.Fatalf("the next edit = %v, want %v", err, given)
			}
			if given == nil {
				awaitSaved(t, service, ids[1], "The next edit.")
			}
			awaitOnlyOpen(t, service, "the kept document to close within its 30 minutes", ids[0])
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAPageOnAKeptDocumentIsJudgedByTheNewSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	service, _, loads, id := newPreloadService(t, ":::callout{#c1}\n- the first item\n- the second item\n:::\n\nOutside paragraph.\n")
	server := newTestServer(t, service)
	edit := func(find, with string) error {
		t.Helper()
		loaded := loadBeforeLock(t.Context(), t, service, id)
		before := loads.loads.Load()
		_, _, err := applyLoadedEdit(service, loaded, id, replaceOp(find, with), nil, func() {})
		if under := loads.loads.Load() - before; under != 0 {
			t.Errorf("the edit to %q loaded the document %d times under the lock, want none", with, under)
		}
		return err
	}
	if err := edit("Outside paragraph.", "Outside paragraph, edited once."); err != nil {
		t.Fatalf("the agent's edit: %v", err)
	}
	settleCurrentGeneration(t, service, id)
	_ = admitSocket(t, server.URL, id, "a page under the first schema").Close()
	requireOpen(t, service, id, "after the agent's edit, its save and a page's visit")

	installNow(t, service, pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs))
	page, response, err := documentDialer(t).Dial(socketURL(server.URL, id), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open a page under a schema whose callout holds paragraphs alone: response=%v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = page.Close() })
	_ = page.SetReadDeadline(socketDeadline(t))
	_, frame, err := page.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
		t.Fatalf("the page's first frame = %q (%v), want the close of a document outside the schema", frame, err)
	}
	if err := edit("edited once", "edited under the narrow schema"); !errors.Is(err, ErrDocOutsideSchema) {
		t.Errorf("an edit under the schema that the document is outside of answered %v, want %v", err, ErrDocOutsideSchema)
	}

	installNow(t, service, pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentBlocks))
	admitSocket(t, server.URL, id, "a page once a callout may hold a list again")
	if err := edit("edited once", "edited twice"); err != nil {
		t.Errorf("an edit once a callout may hold a list again: %v", err)
	}
	if stored := storedMarkdown(t, service.store, id); !strings.Contains(stored, "edited twice") || strings.Contains(stored, "narrow") {
		t.Errorf("the store holds %q, want only the edits that their schema allows", stored)
	}
}
