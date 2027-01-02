//go:build !race && testhooks

package documents_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/docspeer"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const (
	editedAgain     = "The first place, changed."
	againText       = "# Again\n\nThe first place.\n\nThe second place.\n\nThe third place.\n\nThe fourth place.\n"
	rebuiltAgain    = "# Again\n\nThe first place.\n\nA line of the new history.\n"
	typedBeforeEdit = "Typed before the edit."

	writtenElsewhere = "Written by another server. "
	typedFirst       = "Typed first. "
	typedNext        = "Typed next. "
)

type editAgainRig struct {
	*editRig
	logged *apitest.LogBuffer
	typed  *pageTyping
}

type pageTyping struct {
	first []byte
	next  crdt.ID
}

func newEditAgainRig(t *testing.T, customize ...func(*testserver.TestServerOptions)) editAgainRig {
	t.Helper()
	database, tracer := storetest.Open(t), &editTracer{}
	logged, logger := apitest.ServerLog()
	server := newEditServer(t, database, tracer, append(customize, func(options *testserver.TestServerOptions) {
		options.DocumentTestHooks, options.TestHooks, options.Logger = true, true, logger
		options.Persistence = func(database *store.Store) docs.VersionedStore {
			return timedLoadStore{VersionedStore: docs.NewPgVersioned(database), loading: func() error {
				tracer.counts(workLoad, 0)
				return nil
			}}
		}
	})...)
	tracer.countsWork(t)
	server.documents.OnForkPointPositionForTest(func(string) { tracer.counts(workCopy, 0) })
	return editAgainRig{editRig: newEditRigOn(server, newEditServer(t, database, nil), tracer), logged: logged, typed: &pageTyping{}}
}

func stopsTime(options *testserver.TestServerOptions) {
	options.Settle, options.DocumentClock = 0, clocktest.New(time.Now())
}

func (r editAgainRig) document(t *testing.T) editedDocument {
	t.Helper()
	document := r.upload(t, "again.md", againText)
	r.index(t)
	return document
}

func (r editAgainRig) opens(t *testing.T, document editedDocument) {
	t.Helper()
	if err := openDocument(t.Context(), r.documents, document.id); err != nil {
		t.Fatal(err)
	}
}

func (r editAgainRig) closes(t *testing.T, document editedDocument) {
	t.Helper()
	if err := r.documents.Evict(t.Context(), document.id); err != nil {
		t.Fatalf("close the document: %v", err)
	}
}

func (r editAgainRig) storesWaitingUpdate(t *testing.T, document editedDocument) {
	t.Helper()
	peer := crdt.New()
	array := peer.GetArray("gap")
	peer.Transact(func(transaction *crdt.Transaction) { array.Insert(transaction, 0, []any{1}) })
	missing := peer.StateVector()
	peer.Transact(func(transaction *crdt.Transaction) { array.Insert(transaction, 1, []any{2}) })
	if _, err := docs.NewPgVersioned(r.database).AppendUpdate(t.Context(), document.id, crdt.EncodeStateAsUpdateV1(peer, missing)); err != nil {
		t.Fatalf("store an update that waits for a missing one: %v", err)
	}
}

func (r editAgainRig) writesElsewhere(t *testing.T, document editedDocument) {
	t.Helper()
	if err := docs.AppendStoredChangeForTest(t.Context(), r.database, document.id, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		textsOf(fragment)[0].Insert(transaction, 0, writtenElsewhere, nil)
		return nil
	}); err != nil {
		t.Fatalf("store the write of another server: %v", err)
	}
}

func (r editAgainRig) sendsFromPage(t *testing.T, page *apitest.SyncedPeer, document editedDocument, typed []byte, waits bool) {
	t.Helper()
	if err := page.Connection().Write(ygsync.EncodeUpdate(typed)); err != nil {
		t.Fatalf("send what a page typed: %v", err)
	}
	testwait.Until(t, "the store to hold a waiting edit of the page, or none (the waiting parts)", func() (int64, bool) {
		parts := apitest.CountRows(t, r.database, `select count(*) from doc_guarded_ranges where artifact_id = $1`, document.id)
		return parts, parts > 0 == waits
	})
}

func (r editAgainRig) typesElsewhere(t *testing.T, document editedDocument, typed []byte, waits bool) {
	t.Helper()
	page := apitest.ConnectBrowserPeer(t, r.second.documents, document.id)
	testcleanup.Add(t, page.Close)
	r.sendsFromPage(t, page, document, typed, waits)
	page.CloseAndWait(t)
	if err := r.second.documents.Evict(t.Context(), document.id); err != nil {
		t.Fatalf("close the document in the page's server: %v", err)
	}
}

func (r editAgainRig) typesWaitingEdit(t *testing.T, document editedDocument) []byte {
	t.Helper()
	page := decodedState(t, r.stored(t, document))
	text := textsOf(page.GetXmlFragment("prosemirror"))[3]
	r.typed.first = docspeer.Transact(page, func(transaction *crdt.Transaction) { text.Insert(transaction, 0, typedFirst, nil) })
	r.typed.next = crdt.ID{Client: page.ClientID(), Clock: page.StateVector()[page.ClientID()]}
	return docspeer.Transact(page, func(transaction *crdt.Transaction) { text.Insert(transaction, len(typedFirst), typedNext, nil) })
}

func (r editAgainRig) sendsWaitingEdit(t *testing.T, document editedDocument) {
	t.Helper()
	r.typesElsewhere(t, document, r.typesWaitingEdit(t, document), true)
}

func (r editAgainRig) sendsWaitingEditHere(t *testing.T, document editedDocument) {
	t.Helper()
	page := apitest.ConnectBrowserPeer(t, r.documents, document.id)
	testcleanup.Add(t, func() { page.CloseAndWait(t) })
	r.sendsFromPage(t, page, document, r.typesWaitingEdit(t, document), true)
}

func (r editAgainRig) sendsMissingEdit(t *testing.T, document editedDocument) {
	t.Helper()
	r.typesElsewhere(t, document, r.typed.first, false)
}

func (r editAgainRig) refusesWaitingEdit(t *testing.T, document editedDocument) {
	t.Helper()
	won, _, err := docs.NewPgVersioned(r.database).RefuseGuarded(t.Context(), document.id, []crdt.ID{r.typed.next}, errors.New("the test refuses it"))
	if err != nil || len(won) != 1 {
		t.Fatalf("refuse the page's waiting edit: %v, %v", won, err)
	}
}

func (r editAgainRig) rebuilds(t *testing.T, document editedDocument) {
	t.Helper()
	if err := docs.RebuildStoredHistoryForTest(t.Context(), r.database, document.id, rebuiltAgain); err != nil {
		t.Fatal(err)
	}
}

func (r editAgainRig) writesAndCompacts(t *testing.T, document editedDocument) {
	t.Helper()
	r.writes(t, document, replaces("The third place.", "The third place, written since.")...)()
	r.writes(t, document, replaces("The fourth place.", "The fourth place, written since.")...)()
	if folded, err := docs.NewPgVersioned(r.database).Compact(t.Context(), document.id, 1); err != nil || folded == 0 {
		t.Fatalf("compact the history: %d rows, %v", folded, err)
	}
}

func (r editAgainRig) staysBusyUntilTheCommit(t *testing.T, document editedDocument) {
	t.Helper()
	release, err := r.documents.HoldRoomReadForTest(t.Context(), document.id)
	if err != nil {
		t.Fatalf("keep the open document busy: %v", err)
	}
	if err := r.documents.ArmLiveWritePause(document.id, docs.PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the commit: %v", err)
	}
	waits, stop := context.WithCancel(testwait.Context(t))
	var committed sync.WaitGroup
	committed.Go(func() {
		defer release()
		if err := r.documents.AwaitLiveWriteParked(waits, document.id, docs.PauseAfterCommit); err != nil {
			t.Errorf("await the commit of the edit while its document is busy: %v", err)
			return
		}
		release()
		if _, err := r.documents.ReleaseLiveWritePause(document.id, docs.PauseAfterCommit); err != nil {
			t.Errorf("let the edit go on after its commit: %v", err)
		}
	})
	testcleanup.Add(t, func() {
		stop()
		committed.Wait()
	})
}

func (r editAgainRig) typesUnstored(t *testing.T, document editedDocument) {
	t.Helper()
	page := apitest.ConnectBrowserPeer(t, r.documents, document.id)
	testcleanup.Add(t, func() { page.CloseAndWait(t) })
	r.holdsTyping(t, document, page, "The second place.", typedBeforeEdit)
}

func (r editAgainRig) pastesMuch(t *testing.T, document editedDocument) {
	t.Helper()
	page := apitest.ConnectBrowserPeer(t, r.documents, document.id)
	testcleanup.Add(t, func() { page.CloseAndWait(t) })
	replacesTyping := func(typed, with string) {
		page.Edit(t, func(tree *pmdoc.Node) error {
			if !apitest.ReplaceInTextRun(tree, typed, with) {
				return errors.New("the page's document lost what the page pasted")
			}
			return nil
		})
	}
	pasted := strings.Repeat("pasted ", 100_000)
	typesInPage(t, page, "The second place.", pasted)
	replacesTyping(pasted, "")
	typesInPage(t, page, "The second place.", pasted)
	replacesTyping(pasted, " "+typedBeforeEdit)
	r.awaitRoomText(t, document, typedBeforeEdit)
}

func (r editAgainRig) loses(t *testing.T, document editedDocument) {
	t.Helper()
	r.losesTyping(t, document)
}

func (r editAgainRig) installs(t *testing.T, _ editedDocument) {
	t.Helper()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Errorf("install a block schema: %v", err)
	}
}

func (r editAgainRig) installsAtEachCheck(t *testing.T, schemas ...pmdoc.BlockSchema) {
	t.Helper()
	r.documents.OnWriteSchemaCheckForTest(func() {
		if len(schemas) == 0 {
			return
		}
		if err := pmdoc.Install(schemas[0]); err != nil {
			t.Errorf("install a block schema while the edit runs: %v", err)
		}
		schemas = schemas[1:]
	})
	testcleanup.Add(t, func() { r.documents.OnWriteSchemaCheckForTest(nil) })
}

func (r editAgainRig) installsAtCommit(t *testing.T, _ editedDocument) {
	t.Helper()
	r.installsAtEachCheck(t, pmdoctest.CalloutKindCreatableSince(t, 1))
}

func (r editAgainRig) installsTwiceAtCommit(t *testing.T, _ editedDocument) {
	t.Helper()
	r.installsAtEachCheck(t, pmdoctest.CalloutKindDefault(t, 1, "note"), pmdoctest.CalloutKindDefault(t, 1, "warning"))
}

type workUnderLock struct {
	loads, copies, renders int
	again                  accesslog.EditCase
	loadedTwice            bool
}

func (r editAgainRig) worksUnderLock(t *testing.T, document editedDocument, meanwhile func()) (timedEdit, workUnderLock) {
	t.Helper()
	answer := r.answerAround(t, document, editRequest{ops: replaces("The first place.", editedAgain)}, meanwhile)
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	lines := apitest.AccessLines(t, r.logged)
	line := lines[len(lines)-1]
	if route := accesslogtest.Field(line, "route"); !strings.HasSuffix(route, "/edits") {
		t.Fatalf("the newest request line is one of %s, want the edit's:\n%s", route, line)
	}
	return answer.edit, workUnderLock{
		loads: answer.edit.times(workLoad, underTheLock), copies: answer.edit.times(workCopy, underTheLock), renders: answer.edit.times(workRender, underTheLock),
		again:       accesslog.EditCase(accesslogtest.Field(line, "edit_again_under_lock")),
		loadedTwice: accesslogtest.Field(line, "edit_loaded_twice") == "true",
	}
}

//nolint:paralleltest // it counts the loads, copies and renders of the whole process, and swaps pmdoc's block schema for it.
func TestAnEditThatWorksAgainUnderItsLockNamesItsCase(t *testing.T) {
	type step = func(rig editAgainRig, t *testing.T, document editedDocument)
	again := func(loads int, why accesslog.EditCase) workUnderLock {
		return workUnderLock{loads: loads, renders: 1, again: why, loadedTwice: loads == 2}
	}
	rebuilt, compacted := []string{"A line of the new history."}, []string{"The third place, written since.", "The fourth place, written since."}
	for _, test := range []struct {
		name              string
		timeStops         bool
		installs          bool
		before, meanwhile []step
		want              workUnderLock
		texts, gone       []string
	}{
		{name: "nothing happens"},
		{name: "a closed document holds a waiting update", before: []step{editAgainRig.storesWaitingUpdate}},
		{
			name:   "an open document that is free holds a waiting update",
			before: []step{editAgainRig.storesWaitingUpdate, editAgainRig.opens},
			want:   workUnderLock{copies: 1, again: accesslog.EditWaitingUpdate},
		},
		{
			name:   "a closed document holds a page's waiting edit",
			before: []step{editAgainRig.sendsWaitingEdit},
			gone:   []string{typedNext},
		},
		{
			name:      "a write lands beside a page's older waiting edit",
			before:    []step{editAgainRig.sendsWaitingEdit},
			meanwhile: []step{editAgainRig.writesElsewhere},
			texts:     []string{writtenElsewhere}, gone: []string{typedNext},
		},
		{
			name:      "a page's waiting edit gets its missing one",
			before:    []step{editAgainRig.sendsWaitingEdit},
			meanwhile: []step{editAgainRig.sendsMissingEdit},
			texts:     []string{typedFirst + typedNext},
		},
		{
			name:      "a page's waiting edit is refused",
			before:    []step{editAgainRig.sendsWaitingEdit},
			meanwhile: []step{editAgainRig.refusesWaitingEdit},
			gone:      []string{typedNext},
		},
		{
			name: "an open document that is busy holds a page's waiting edit", timeStops: true,
			before:    []step{editAgainRig.sendsWaitingEdit, editAgainRig.opens},
			meanwhile: []step{editAgainRig.staysBusyUntilTheCommit, editAgainRig.writesElsewhere},
			texts:     []string{writtenElsewhere}, gone: []string{typedNext},
		},
		{
			name:      "a page's waiting edit since the load",
			meanwhile: []step{editAgainRig.sendsWaitingEdit},
			want:      again(1, accesslog.EditUnfitUpdate), gone: []string{typedNext},
		},
		{name: "an install before the edit of an open document", installs: true, before: []step{editAgainRig.opens, editAgainRig.installs}},
		{
			name: "an open document that is busy and lacks no write holds a waiting update", timeStops: true,
			before:    []step{editAgainRig.storesWaitingUpdate, editAgainRig.opens},
			meanwhile: []step{editAgainRig.staysBusyUntilTheCommit},
			want:      workUnderLock{copies: 1, again: accesslog.EditWaitingUpdate},
		},
		{
			name: "a waiting update and a write since the copy of an open document", timeStops: true,
			before:    []step{editAgainRig.opens},
			meanwhile: []step{editAgainRig.storesWaitingUpdate, editAgainRig.writesElsewhere},
			want:      workUnderLock{copies: 1, again: accesslog.EditWaitingUpdate}, texts: []string{writtenElsewhere},
		},
		{
			name: "a page's waiting edit and a write since the copy of an open document", timeStops: true,
			before:    []step{editAgainRig.opens},
			meanwhile: []step{editAgainRig.sendsWaitingEditHere, editAgainRig.writesElsewhere},
			texts:     []string{writtenElsewhere}, gone: []string{typedNext},
		},
		{
			name: "a waiting edit of another server's page and a write since the copy of an open document", timeStops: true,
			before:    []step{editAgainRig.opens},
			meanwhile: []step{editAgainRig.sendsWaitingEdit, editAgainRig.writesElsewhere},
			texts:     []string{writtenElsewhere}, gone: []string{typedNext},
		},
		{
			name: "a closed document opens after the load", timeStops: true,
			meanwhile: []step{editAgainRig.opens},
		},
		{
			name: "an open document closes and opens again after the copy", timeStops: true,
			before: []step{editAgainRig.opens}, meanwhile: []step{editAgainRig.closes, editAgainRig.opens},
		},
		{
			name: "an open document that is busy holds a waiting update", timeStops: true,
			before:    []step{editAgainRig.storesWaitingUpdate, editAgainRig.opens},
			meanwhile: []step{editAgainRig.staysBusyUntilTheCommit, editAgainRig.writesElsewhere},
			want:      again(1, accesslog.EditWaitingUpdate), texts: []string{writtenElsewhere},
		},
		{
			name: "an install between the load and the lock", installs: true,
			meanwhile: []step{editAgainRig.installs},
			want:      again(0, accesslog.EditNewSchema),
		},
		{
			name: "an install while the edit of a closed document runs", installs: true,
			before: []step{editAgainRig.installsAtCommit},
			want:   again(1, accesslog.EditNewSchema),
		},
		{
			name: "two installs while the edit of a closed document runs", installs: true,
			before: []step{editAgainRig.installsTwiceAtCommit},
			want:   workUnderLock{loads: 2, renders: 2, again: accesslog.EditNewSchema, loadedTwice: true},
		},
		{
			name: "an install while the edit of an open document runs", installs: true,
			before: []step{editAgainRig.opens, editAgainRig.installsAtCommit},
			want:   workUnderLock{copies: 1, renders: 1, again: accesslog.EditNewSchema},
		},
		{
			name:      "a replaced history",
			meanwhile: []step{editAgainRig.rebuilds},
			want:      again(1, accesslog.EditReplacedHistory), texts: rebuilt,
		},
		{
			name:      "a replaced history that holds a waiting update",
			meanwhile: []step{editAgainRig.rebuilds, editAgainRig.storesWaitingUpdate},
			want:      again(2, accesslog.EditReplacedHistory), texts: rebuilt,
		},
		{
			name:      "a compaction of what was stored since the load",
			meanwhile: []step{editAgainRig.writesAndCompacts},
			want:      again(1, accesslog.EditCompactedHistory), texts: compacted,
		},
		{
			name:      "a compaction, and a waiting update after it",
			meanwhile: []step{editAgainRig.writesAndCompacts, editAgainRig.storesWaitingUpdate},
			want:      again(2, accesslog.EditCompactedHistory), texts: compacted,
		},
		{
			name:      "a page's text that the store refused",
			before:    []step{editAgainRig.typesUnstored},
			meanwhile: []step{editAgainRig.loses},
			want:      again(1, accesslog.EditUnstoredText), gone: []string{typedBeforeEdit},
		},
		{
			name:      "a page's text that the store refused, and the document open again",
			before:    []step{editAgainRig.typesUnstored},
			meanwhile: []step{editAgainRig.loses, editAgainRig.opens},
			want:      workUnderLock{copies: 1, again: accesslog.EditUnstoredText}, gone: []string{typedBeforeEdit},
		},
		{
			name: "more than 1 MiB of a page's changes since the copy of an open document", timeStops: true,
			before: []step{editAgainRig.opens}, meanwhile: []step{editAgainRig.pastesMuch},
			texts: []string{typedBeforeEdit}, gone: []string{"pasted"},
		},
		{
			name:      "a waiting update since the load",
			meanwhile: []step{editAgainRig.storesWaitingUpdate},
			want:      again(1, accesslog.EditUnfitUpdate),
		},
		{
			name: "a waiting update since the copy of an open document that is busy", timeStops: true,
			before:    []step{editAgainRig.opens},
			meanwhile: []step{editAgainRig.staysBusyUntilTheCommit, editAgainRig.storesWaitingUpdate},
			want:      again(1, accesslog.EditUnfitUpdate),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.installs {
				pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			}
			var customize []func(*testserver.TestServerOptions)
			if test.timeStops {
				customize = append(customize, stopsTime)
			}
			rig := newEditAgainRig(t, customize...)
			document := rig.document(t)
			for _, acts := range test.before {
				acts(rig, t, document)
			}

			_, did := rig.worksUnderLock(t, document, func() {
				for _, acts := range test.meanwhile {
					acts(rig, t, document)
				}
			})

			if did != test.want {
				t.Errorf("under its lock the edit did %+v, want %+v", did, test.want)
			}
			rig.requireTexts(t, document, append(test.texts, editedAgain), append(test.gone, "The first place."))
		})
	}
}

func TestAnEditThatRunsAgainNamesOnlyTheCaseOfItsLastRun(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	server := newEditServer(t, storetest.Open(t), nil, func(options *testserver.TestServerOptions) {
		options.DocumentTestHooks, options.TestHooks, options.Logger = true, true, logger
	})
	document := server.upload(t, "again.md", againText)
	attempts := testserver.RefuseCommits(server.served, http.MethodPost+" /api/v2/artifacts/"+document.id+"/edits", 1)
	if err := server.documents.ArmLiveWritePause(document.id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("arm the pause before the lock: %v", err)
	}
	testcleanup.Add(t, func() { _, _ = server.documents.ReleaseLiveWritePause(document.id, docs.PauseBeforeLock) })
	answered := make(chan error, 1)
	go func() {
		answered <- server.send(t, t.Context(), document, replaces("The first place.", editedAgain), nil)
	}()
	if err := server.documents.AwaitLiveWriteParked(testwait.Context(t), document.id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("await the edit between its load and its lock: %v", err)
	}
	if err := docs.RebuildStoredHistoryForTest(t.Context(), server.database, document.id, rebuiltAgain); err != nil {
		t.Fatal(err)
	}
	if released, err := server.documents.ReleaseLiveWritePause(document.id, docs.PauseBeforeLock); err != nil || !released {
		t.Fatalf("let the edit take its lock: released=%t, %v", released, err)
	}
	if err := testwait.Receive(t, "the answer to the edit", answered); err != nil {
		t.Fatal(err)
	}
	if ran := len(attempts()); ran != 2 {
		t.Fatalf("the edit ran %d times, want twice: its first commit is refused", ran)
	}
	lines := apitest.AccessLines(t, logged)
	line := lines[len(lines)-1]
	for field, want := range map[string]string{"edit_runs": "2", "edit_again_under_lock": "", "edit_loaded_twice": ""} {
		if got := accesslogtest.Field(line, field); got != want {
			t.Errorf("%s = %q, want %q, since only the run that stored nothing met a replaced history:\n%s", field, got, want, line)
		}
	}
}

//nolint:paralleltest // it counts the loads and renders of the whole process, which a test beside it would add to.
func TestAnEditStoresThePagesTextOfADocumentThatIsBusy(t *testing.T) {
	const typedLater = "Typed after the edit's copy."
	rig := newEditAgainRig(t, stopsTime)
	document := rig.document(t)
	page := apitest.ConnectBrowserPeer(t, rig.documents, document.id)
	testcleanup.Add(t, func() { page.CloseAndWait(t) })
	rig.holdsTyping(t, document, page, "The second place.", typedBeforeEdit)

	edit, did := rig.worksUnderLock(t, document, func() {
		typesInPage(t, page, "The third place.", " "+typedLater)
		rig.awaitRoomText(t, document, typedLater)
		rig.staysBusyUntilTheCommit(t, document)
		rig.writesElsewhere(t, document)
	})

	if before := edit.times(workLoad, beforeTheLock); before != 0 || did != (workUnderLock{}) {
		t.Errorf("the edit loaded its document %d times before its lock and did %+v under it, want neither", before, did)
	}
	rig.requireTexts(t, document, []string{editedAgain, typedBeforeEdit, writtenElsewhere}, []string{"The first place.", typedLater})
	versions := rig.versions(t, document)
	if newest := versions[len(versions)-1]; !strings.Contains(newest.markdown, typedBeforeEdit) || !slices.Equal(newest.authors, []string{"session", "user"}) {
		t.Errorf("the edit's version is %+v, want it with the page's text, by the agent and the person", newest)
	}

	rig.storesTyping(t, document)
	testwait.Until(t, "the page's next save to store what it typed after the edit's copy", func() (string, bool) {
		text := pmdoc.TextContent(treeOf(t, decodedState(t, rig.stored(t, document))))
		return text, strings.Contains(text, typedLater)
	})
	rig.awaitRoomText(t, document, editedAgain)
	stored := pmdoc.TextContent(treeOf(t, decodedState(t, rig.stored(t, document))))
	for _, text := range []string{editedAgain, typedBeforeEdit, typedLater, writtenElsewhere} {
		if times := strings.Count(stored, text); times != 1 {
			t.Errorf("the stored document holds %q %d times, want once: %q", text, times, stored)
		}
	}
}
