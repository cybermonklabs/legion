//go:build !race && testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roomQuestionWait = 500 * time.Millisecond

type roomQuestion struct {
	Kind  string `json:"kind"`
	Room  string `json:"room"`
	heard time.Time
}

func newServerEditRig(t *testing.T, database *store.Store, customize ...func(*testServerOptions)) *editRig {
	t.Helper()
	tracer := &editTracer{}
	start := func(queryTracer pgx.QueryTracer) *editServer {
		quiet := slog.New(slog.DiscardHandler)
		options := testServerOptions{
			store: database, tracer: queryTracer, settle: time.Hour, logger: quiet,
			docsTestOptions: docsTestOptions{
				documentSocket: true, leavesOwedSettlements: true, documentLogger: quiet,
			},
			graphTestOptions: graphTestOptions{graphExcerptLogs: quiet},
		}
		for _, change := range customize {
			change(&options)
		}
		handler, deps, _, stop := newStoppableTestServer(t, options)
		testcleanup.Add(t, stop)
		return &editServer{handler: handler, database: database, documents: deps.Docs.(*docs.Service), stop: stop}
	}
	return &editRig{editServer: start(tracer), second: start(nil), tracer: tracer}
}

func (e timedEdit) phaseAt(when time.Time) editPhase {
	if when.Before(e.granted) {
		return beforeTheLock
	}
	if when.Before(e.granted.Add(e.hold)) {
		return underTheLock
	}
	return afterTheCommit
}

func listenInSilence(t *testing.T, database *store.Store) <-chan roomQuestion {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	conn, err := database.Pool.Dedicated(ctx, docs.ListenerApplicationPrefix+uuid.NewString())
	if err != nil {
		stop()
		t.Fatalf("connect the silent server: %v", err)
	}
	questions, ended := make(chan roomQuestion, 16), make(chan struct{})
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "listen dispatch_doc_query"); err != nil {
		stop()
		t.Fatalf("listen for the other servers' questions: %v", err)
	}
	go func() {
		defer close(ended)
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			question := roomQuestion{heard: time.Now()}
			if err := json.Unmarshal([]byte(notification.Payload), &question); err != nil {
				t.Errorf("a question that does not decode: %v", err)
			}
			select {
			case questions <- question:
			case <-ctx.Done():
				return
			}
		}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-ended
	})
	return questions
}

func runCancelableDocumentRoomSync(t *testing.T, database *store.Store, documentService *docs.Service) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "dispatch test", Dial: documentListenerDial(database, documentService)}
	run := documentService.RegisterRoomSync(hub)
	listening := make(chan struct{}, 1)
	hub.OnConnected(func() {
		select {
		case listening <- struct{}{}:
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
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			running.Wait()
		}()
		testwait.ReceiveInCleanup(t, "the document service's room sync and its listener hub to stop", ended)
	})
	testwait.Receive(t, "the document service's listener hub to listen", listening)
}

type editAnswer struct {
	edit timedEdit
	err  error
}

func (r *editRig) sends(t *testing.T, document editedDocument, edit editRequest) <-chan editAnswer {
	t.Helper()
	answered := make(chan editAnswer, 1)
	go func() {
		timed, err := r.try(t, document, edit)
		answered <- editAnswer{edit: timed, err: err}
	}()
	return answered
}

func replaces(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

func requireEditRefused(t *testing.T, what string, err error, code apicode.Code) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), code.V1Name()) {
		t.Fatalf("%s: %v, want the refusal %s", what, err, code.V1Name())
	}
}

func TestAnEditAsksTheOtherServersBeforeItsLock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		edit        editRequest
		text        string
		conditional bool
	}{
		{"without a precondition", editRequest{ops: replaces("The first place.", "The first place again.")}, "The first place again.", false},
		{"with a precondition", editRequest{ops: replaces("The second place.", "The second place again.")}, "The second place again.", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			rig := newServerEditRig(t, storetest.Open(t), func(options *testServerOptions) { options.documentClock, options.settle = fake, 0 })
			document := rig.upload(t, "asked.md", "# Asked\n\nThe first place.\n\nThe second place.\n")
			if test.conditional {
				test.edit.guard = rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The second place.")})
			}
			runDocumentRoomSync(t, rig.database, rig.documents)
			questions := listenInSilence(t, rig.database)
			answered := rig.sends(t, document, test.edit)
			var heard []roomQuestion
			for range 3 {
				fake.AwaitArmedAt(t, fmt.Sprintf("the wait for the silent server's answer after %d questions", len(heard)), fake.Now().Add(roomQuestionWait))
				heard = append(heard, testwait.Receive(t, "the question that the edit waits on", questions))
				fake.Advance(roomQuestionWait)
			}
			got := testwait.Receive(t, "the edit's answer once its third wait ended", answered)
			if got.err != nil {
				t.Fatal(got.err)
			}
			asked := make([]string, 0, len(heard))
			for _, question := range heard {
				asked = append(asked, question.Kind+" "+string(got.edit.phaseAt(question.heard)))
			}
			if want := []string{
				"flush " + string(beforeTheLock), "share " + string(underTheLock), "flush " + string(afterTheCommit),
			}; !slices.Equal(asked, want) {
				t.Errorf("the edit asked the silent server %q, want %q", asked, want)
			}
			rig.blockWith(t, document, test.text)
		})
	}
}

type heldPage struct {
	rig      *editRig
	document editedDocument
	page     *syncedPeer
}

func openHeldPage(t *testing.T) *heldPage {
	t.Helper()
	rig := newServerEditRig(t, storetest.Open(t), func(options *testServerOptions) { options.documentTestHooks = true })
	document := rig.upload(t, "held.md", "# Held\n\nThe first place.\n\nThe second place.\n")
	runDocumentRoomSync(t, rig.database, rig.documents)
	runDocumentRoomSync(t, rig.database, rig.second.documents)
	page := connectBrowserPeer(t, rig.second.documents, document.id)
	testcleanup.Add(t, func() {
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		payload, err := json.Marshal(map[string]string{"id": uuid.NewString(), "s": rig.documents.ProcessID(), "room": document.id, "kind": "flush"})
		if err != nil {
			t.Errorf("encode the cleanup flush of the held room: %v", err)
		} else if _, err := rig.database.Pool.Exec(ctx, "select pg_notify('dispatch_doc_query', $1)", string(payload)); err != nil {
			t.Errorf("release the held room's persistence: %v", err)
		}
		if err := rig.second.documents.IdleForTest(ctx); err != nil {
			t.Errorf("drain the held room before closing its page: %v", err)
		}
		page.closeAndWait(t)
	})
	return &heldPage{rig: rig, document: document, page: page}
}

func (h *heldPage) changes(t *testing.T, change func(*pmdoc.Node) error, changed func(text string) bool) {
	t.Helper()
	before := h.rig.stored(t, h.document)
	if err := h.rig.second.documents.HoldRoomPersistenceUntilFlush(h.document.id, time.Hour); err != nil {
		t.Fatalf("hold what the other server stores of its room: %v", err)
	}
	h.page.edit(t, change)
	testwait.Until(t, "the other server's room to hold the page's change (the room's text)", func() (string, bool) {
		text, err := h.rig.second.documents.Text(context.Background(), h.document.id)
		if err != nil {
			t.Fatalf("read the other server's room: %v", err)
		}
		return text, changed(text)
	})
	if !bytes.Equal(h.rig.stored(t, h.document), before) {
		t.Fatal("the other server stored the page's change, so no edit meets one that it holds")
	}
}

func (h *heldPage) requireStored(t *testing.T, want, gone string) {
	t.Helper()
	text := pmdoc.TextContent(treeOf(t, decodedState(t, h.rig.stored(t, h.document))))
	if !strings.Contains(text, want) || strings.Contains(text, gone) {
		t.Errorf("the stored document reads %q, want it with %q and without %q", text, want, gone)
	}
}

func TestAnEditStoresTheTextTheOtherServerHeld(t *testing.T) {
	t.Parallel()
	t.Run("held when the edit asks", func(t *testing.T) {
		held := openHeldPage(t)
		held.changes(t, func(tree *pmdoc.Node) error {
			if !replaceInTextRun(tree, "The second place.", "What the page typed.") {
				return errors.New("the page's document has no second place")
			}
			return nil
		}, func(text string) bool { return strings.Contains(text, "What the page typed.") })

		held.rig.edit(t, held.document, editRequest{ops: replaces("What the page typed.", "What the page typed, and an agent changed.")})

		held.requireStored(t, "What the page typed, and an agent changed.", "The second place.")
	})

	t.Run("taken after the answer and before the lock", func(t *testing.T) {
		held := openHeldPage(t)
		rig, document := held.rig, held.document
		ctx := context.Background()
		holder, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds the issue's lock: %v", err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
		if err := store.LockOwner(ctx, holder, store.IssueOwner(document.issue)); err != nil {
			t.Fatal(err)
		}
		answered := rig.sends(t, document, editRequest{ops: replaces("The first place.", "The first place, changed by an agent.")})
		if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, rig.database, "the edit", answered); ended {
			t.Fatalf("the edit ended (%v) while another transaction held its issue's lock", early.err)
		}
		held.changes(t, func(tree *pmdoc.Node) error {
			tree.Children = slices.DeleteFunc(tree.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == "The first place." })
			return nil
		}, func(text string) bool { return !strings.Contains(text, "The first place.") })
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("release the issue's lock: %v", err)
		}
		refused := testwait.Receive(t, "the answer to the edit whose text the page deleted", answered)
		requireEditRefused(t, "the edit of the text that the page deleted", refused.err, apicode.EditLostToConcurrentChange)

		rig.edit(t, document, editRequest{ops: replaces("The second place.", "The second place, changed by an agent.")})

		held.requireStored(t, "The second place, changed by an agent.", "The first place")
	})
}

func TestAnEditWithoutAPreconditionIsNotRefusedByAFullQueue(t *testing.T) {
	t.Parallel()
	const waitingElsewhere = 32
	rig := newServerEditRig(t, storetest.Open(t))
	document := rig.upload(t, "queued.md", "# Queued\n\nThe first place.\n\nThe second place.\n")
	guard := rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The second place.")})
	runDocumentRoomSync(t, rig.database, rig.documents)
	runDocumentRoomSync(t, rig.database, rig.second.documents)
	seedExec(t, rig.database, "the edits that wait on the other server",
		`insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, $2, $3)`,
		document.id, rig.second.documents.ProcessID(), waitingElsewhere)

	_, err := rig.try(t, document, editRequest{ops: replaces("The second place.", "The second place again."), guard: guard})
	requireEditRefused(t, "an edit with a precondition behind 32 others", err, apicode.EditQueueFull)

	rig.edit(t, document, editRequest{ops: replaces("The first place.", "The first place again.")})
	rig.blockWith(t, document, "The first place again.")
}

func TestAnEditsRoomQuestionMarkAppliesOnlyToItsDocument(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newServerEditRig(t, storetest.Open(t), func(options *testServerOptions) { options.documentClock, options.settle = fake, 0 })
	first := rig.upload(t, "first.md", "# First\n\nThe first document.\n")
	second := rig.upload(t, "second.md", "# Second\n\nThe second document.\n")
	runDocumentRoomSync(t, rig.database, rig.documents)
	page := connectBrowserPeer(t, rig.documents, first.id)
	testcleanup.Add(t, page.close)
	questions := listenInSilence(t, rig.database)
	type loaded struct {
		ctx     context.Context
		release func()
		err     error
	}
	ready := make(chan loaded, 1)
	go func() {
		ctx, release, err := rig.documents.LoadBeforeLock(testwait.Context(t), first.id, false)
		ready <- loaded{ctx: ctx, release: release, err: err}
	}()
	fake.AwaitArmedAt(t, "the first document's question", fake.Now().Add(roomQuestionWait))
	if question := testwait.Receive(t, "the first document's flush", questions); question.Kind != "flush" || question.Room != first.id {
		t.Fatalf("the first document asked %+v, want its flush", question)
	}
	fake.Advance(roomQuestionWait)
	marked := testwait.Receive(t, "the first document's prepared edit", ready)
	if marked.err != nil {
		t.Fatal(marked.err)
	}
	defer marked.release()
	tx, err := rig.database.Pool.Begin(marked.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := rig.documents.Join(marked.ctx, tx)
	defer ledger.Discard()
	answered := make(chan error, 1)
	go func() { answered <- rig.documents.JoinWrite(joined, second.id) }()
	at := fake.Now().Add(roomQuestionWait)
	testwait.UntilBeforeAnswer(t, "the second document's own question to wait for its answer", "joining the second document's write", answered, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
	if question := testwait.Receive(t, "the second document's flush", questions); question.Kind != "flush" || question.Room != second.id {
		t.Fatalf("the second document asked %+v, want its flush", question)
	}
	fake.Advance(roomQuestionWait)
	if err := testwait.Receive(t, "joining the second document's write", answered); err != nil {
		t.Fatal(err)
	}
}

func TestACanceledRoomQuestionReleasesTheEditsTurn(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
			fake := clocktest.New(time.Now())
			rig := newServerEditRig(t, storetest.Open(t), func(options *testServerOptions) { options.documentClock, options.settle = fake, 0 })
			document := rig.upload(t, "canceled.md", "# Canceled\n\nThe document.\n")
			runCancelableDocumentRoomSync(t, rig.database, rig.documents)
			questions := listenInSilence(t, rig.database)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answered := make(chan error, 1)
			go func() {
				_, release, err := rig.documents.LoadBeforeLock(ctx, document.id, conditional)
				if err == nil {
					release()
				}
				answered <- err
			}()
			fake.AwaitArmedAt(t, "the question to cancel", fake.Now().Add(roomQuestionWait))
			testwait.Receive(t, "the question whose caller cancels", questions)
			cancel()
			if err := testwait.Receive(t, "the canceled question's error", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the canceled question returned %v, want context.Canceled", err)
			}
			nextCtx, stopNext := context.WithCancel(testwait.Context(t))
			nextEnded := make(chan struct{})
			defer func() {
				stopNext()
				testwait.ReceiveInCleanup(t, "the next edit's preparation to stop", nextEnded)
			}()
			go func() {
				defer close(nextEnded)
				_, release, err := rig.documents.LoadBeforeLock(nextCtx, document.id, conditional)
				if err == nil {
					release()
				}
				answered <- err
			}()
			select {
			case <-questions:
			case err := <-answered:
				t.Fatalf("the next edit did not take the released turn: %v", err)
			}
			fake.AwaitArmedAt(t, "the next edit's question after it takes the released turn", fake.Now().Add(roomQuestionWait))
			fake.Advance(roomQuestionWait)
			if err := testwait.Receive(t, "the next edit's prepared document", answered); err != nil {
				t.Fatal(err)
			}
		})
	}
}
