//go:build !race && testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roomQuestionWait = 500 * time.Millisecond

type roomQuestion struct {
	Kind  string `json:"kind"`
	heard time.Time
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

func requireRefusal(t *testing.T, what string, err error, code apicode.Code) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), code.V1Name()) {
		t.Fatalf("%s: %v, want the refusal %s", what, err, code.V1Name())
	}
}

//nolint:paralleltest // its rig counts the work of the whole process, which a test beside it would add to.
func TestAnEditAsksTheOtherServersBeforeItsLock(t *testing.T) {
	fake := clocktest.New(time.Now())
	rig := newEditRig(t, storetest.Open(t), func(options *testServerOptions) { options.documentClock, options.settle = fake, 0 })
	document := rig.upload(t, "asked.md", "# Asked\n\nThe first place.\n\nThe second place.\n")
	guard := rig.guard(t, document, rig.blockWith(t, document, "The second place."))
	runDocumentRoomSync(t, rig.database, rig.documents)
	questions := listenInSilence(t, rig.database)
	for _, test := range []struct {
		name string
		edit editRequest
		text string
	}{
		{"without a precondition", editRequest{ops: replaces("The first place.", "The first place again.")}, "The first place again."},
		{"with a precondition", editRequest{ops: replaces("The second place.", "The second place again."), guard: guard}, "The second place again."},
	} {
		t.Run(test.name, func(t *testing.T) {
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
	rig := newEditRig(t, storetest.Open(t), func(options *testServerOptions) { options.documentTestHooks = true })
	document := rig.upload(t, "held.md", "# Held\n\nThe first place.\n\nThe second place.\n")
	runDocumentRoomSync(t, rig.database, rig.documents)
	runDocumentRoomSync(t, rig.database, rig.second.documents)
	page := connectBrowserPeer(t, rig.second.documents, document.id)
	testcleanup.Add(t, page.close)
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

//nolint:paralleltest // its rig counts the work of the whole process, which a test beside it would add to.
func TestAnEditStoresTheTextTheOtherServerHeld(t *testing.T) {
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
		requireRefusal(t, "the edit of the text that the page deleted", refused.err, apicode.EditLostToConcurrentChange)

		rig.edit(t, document, editRequest{ops: replaces("The second place.", "The second place, changed by an agent.")})

		held.requireStored(t, "The second place, changed by an agent.", "The first place")
	})
}

//nolint:paralleltest // its rig counts the work of the whole process, which a test beside it would add to.
func TestAnEditWithoutAPreconditionIsNotRefusedByAFullQueue(t *testing.T) {
	const waitingElsewhere = 32
	rig := newEditRig(t, storetest.Open(t))
	document := rig.upload(t, "queued.md", "# Queued\n\nThe first place.\n\nThe second place.\n")
	guard := rig.guard(t, document, rig.blockWith(t, document, "The second place."))
	runDocumentRoomSync(t, rig.database, rig.documents)
	runDocumentRoomSync(t, rig.database, rig.second.documents)
	seedExec(t, rig.database, "the edits that wait on the other server",
		`insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, $2, $3)`,
		document.id, rig.second.documents.ProcessID(), waitingElsewhere)

	_, err := rig.try(t, document, editRequest{ops: replaces("The second place.", "The second place again."), guard: guard})
	requireRefusal(t, "an edit with a precondition behind 32 others", err, apicode.EditQueueFull)

	rig.edit(t, document, editRequest{ops: replaces("The first place.", "The first place again.")})
	rig.blockWith(t, document, "The first place again.")
}
