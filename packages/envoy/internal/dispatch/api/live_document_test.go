package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The document view's rows: a page subscribes
// {"kind":"document","artifact_id":...} on GET /ws/live and is sent
// one document_start, then a document frame at each change of the text read's token or of the
// editor count, and nothing for a read that changed neither. Every "no frame" row is bracketed: a
// row whose subscription stays reads the frame of a later change it makes as the very next frame
// of that subscription, and a row whose subscription was refused, ended or unsubscribed keeps a
// second subscription, a document view of another document, and reads that view's frame of a
// change with no frame of the silent sub before it.

// State table row 1: a subscription to a readable document is answered one document_start whose
// token, unsettled and version are the text read's, and nobody edits it, so its count is 0. The
// next frame of the subscription is the change a later edit makes, not a second start.
func TestADocumentViewAnswersASubscribeWithItsStart(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A watched document", "The watched text.")
	client := rig.dial(t)

	start := subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)
	requireDocumentState(t, "the start of doc-1", start.Token, start.Unsettled, start.Version,
		readDocumentText(t, rig.handler, issue.PrimaryArtifactID))
	requireEditors(t, "the start of doc-1", start.Editors, 0)

	rig.edit(t, issue.PrimaryArtifactID, "A later edit.\n")
	edited := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "doc-1's frame after its start", frame.Token, frame.Unsettled, frame.Version, edited)
}

// A view is refused with the code the text
// read of the same id refuses alice with, and no start: an id no artifact holds and a string that
// is no id ARTIFACT_TEXT_NOT_FOUND, a file NOT_DOCUMENT, a document the service cannot read the
// code documentErrorCode gives (a document holding an element this build does not know,
// DOC_NEWER_CONTENT). A subscribe carrying a resume, which the decoded LiveSubscribe keeps, is
// INVALID_FRAME: the view takes none. The socket's control subscription then reads its own frame
// of a change with no frame of a refused sub before it.
func TestADocumentViewRefusesWhatTheTextReadRefuses(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Refusals", "The control text.")
	control := issue.PrimaryArtifactID
	file := uploadVersions(t, rig.handler, "/api/v1/issues/"+issue.Key, "data.bin", "application/octet-stream", []byte("not a document")).ID
	newer := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "newer.md", "before\n").Artifact.ID
	if err := rig.documents.InjectUnknownElementForTest(context.Background(), newer); err != nil {
		t.Fatalf("write an element this build does not know into %s: %v", newer, err)
	}
	client := rig.dial(t)
	subscribeDocument(t, client, "control", control)

	refused := []string{}
	for _, refusal := range []struct {
		sub, what, artifactID, resume, want string
	}{
		{"missing", "an id no artifact holds", uuid.NewString(), "", apicode.ArtifactTextNotFound.V1Name()},
		{"no-id", "a string that is no id", "not-an-id", "", apicode.ArtifactTextNotFound.V1Name()},
		{"file", "a file", file, "", apicode.NotDocument.V1Name()},
		{"newer", "a document holding an element this build does not know", newer, "", apicode.DocNewerContent.V1Name()},
		{"resume", "a readable document, with a resume", control, `{"since":"1"}`, "INVALID_FRAME"},
	} {
		if refusal.resume == "" {
			if code := textReadRefusal(t, rig.handler, refusal.artifactID); code != refusal.want {
				t.Fatalf("the text read of %s refuses %s, want %s", refusal.what, code, refusal.want)
			}
		}
		client.send(t, liveSubscribe(refusal.sub, documentView(refusal.artifactID), refusal.resume))
		if got := awaitDocumentRefusal(t, client, refusal.sub); got.Code != refusal.want {
			t.Fatalf("a document view of %s is refused %+v, want %s", refusal.what, got, refusal.want)
		}
		refused = append(refused, refusal.sub)
	}

	rig.edit(t, control, "A change the control reads.\n")
	changed := readDocumentText(t, rig.handler, control)
	if frame := awaitDocumentFrame(t, client, "control"); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s; %v were refused and sent nothing", frame.Token, changed.Token, refused)
	}
}

// State table row 4a: a view member other than kind and artifact_id is ignored, as every client
// frame ignores a member it does not declare (decodeSocketClientFrame), so the view is served as
// one without it. The other views decode beside an artifact_id member of any type,
// which they do not read: an events view is started, and an agent view is answered what this
// deployment, with no agent relay, answers it.
func TestADocumentViewIgnoresAViewMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An unexpected member", "The watched text.")
	client := rig.dial(t)

	client.sendText(t, []byte(`{"type":"subscribe","sub":"doc-1","view":{"kind":"document","artifact_id":"`+
		issue.PrimaryArtifactID+`","unexpected":true}}`))
	start := awaitDocumentStart(t, client, "doc-1")
	requireDocumentState(t, "the start of a view with an undeclared member", start.Token, start.Unsettled, start.Version,
		readDocumentText(t, rig.handler, issue.PrimaryArtifactID))

	other := rig.dial(t)
	other.sendText(t, []byte(`{"type":"subscribe","sub":"events-1","view":{"kind":"events","artifact_id":42}}`))
	eventsStart(t, other, "events-1")
	other.sendText(t, []byte(`{"type":"subscribe","sub":"agent-1","view":{"kind":"agent","session_id":"`+
		uuid.NewString()+`","artifact_id":{"id":1}}}`))
	other.refusal(t, "agent-1", apicode.StreamUnavailable.V1Name())
}

// An API edit, with no room, changes the token, and the view
// sends a document frame whose token, unsettled and version are the text read's after the edit.
func TestADocumentViewSendsAFrameWhenItsTokenChanges(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An edited document", "The watched text.")
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)

	rig.edit(t, issue.PrimaryArtifactID, "An API edit, with no room.\n")
	edited := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)
	if edited.Token == start.Token {
		t.Fatalf("the edit left the token at %s", start.Token)
	}
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the edit", frame.Token, frame.Unsettled, frame.Version, edited)
	requireEditors(t, "the frame of the edit", frame.Editors, 0)
}

// A comment's mark alone changes the token, not the markdown,
// and the view sends a document frame with the text read's new token.
func TestADocumentViewSendsAFrameWhenAMarkChangesItsToken(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A commented document", "The watched text.")
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)
	before := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)

	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Why watched?", "anchor": map[string]any{"artifact": "spec", "quote": "watched"},
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("comment on the quote: status=%d body=%s", created.Code, created.Body.String())
	}
	marked := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)
	if marked.Markdown != before.Markdown || marked.Token == before.Token {
		t.Fatalf("the comment left markdown %q token %s from %q token %s, want the same markdown under a new token: a mark alone",
			marked.Markdown, marked.Token, before.Markdown, before.Token)
	}
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the comment's mark", frame.Token, frame.Unsettled, frame.Version, marked)
}

// State table row 8: a wake whose read changed neither the token nor the count sends no frame. A
// browser types, so the text is unsettled; the settlement versions that same text, which moves
// the version and unsettled and neither value a frame is sent for, and the watch reads it and
// sends nothing; the next frame is the next real change's.
func TestADocumentViewSendsNoFrameForAReadThatChangedNothing(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A settled document", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	joined := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor joining", joined.Editors, 1)
	if joined.Token != start.Token {
		t.Fatalf("alice's editor joining moved the token from %s to %s", start.Token, joined.Token)
	}
	editor.appendParagraph(t, "Typed in the room.")
	editor.barrier(t)
	typed := readDocumentText(t, rig.handler, artifactID)
	if !typed.Unsettled {
		t.Fatalf("the typed text reads settled (version %s): the row needs unsettled text to settle", countText(typed.Version))
	}
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of alice's typing", frame.Token, frame.Unsettled, frame.Version, typed)

	if _, err := settleDocumentVersion(rig.database, rig.documents, artifactID, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("settle the typed text: %v", err)
	}
	settled := readDocumentText(t, rig.handler, artifactID)
	if settled.Token != typed.Token || settled.Unsettled {
		t.Fatalf("the settlement left token %s unsettled %t, want the typed text's token %s settled", settled.Token, settled.Unsettled, typed.Token)
	}
	rig.awaitWatchRead(t, artifactID, "the watch's read of the settlement")
	requireNoFrameUnread(t, client, "a read of the settlement, which changed neither the token nor the count")

	editor.appendParagraph(t, "Typed again.")
	editor.barrier(t)
	again := readDocumentText(t, rig.handler, artifactID)
	next := awaitDocumentFrame(t, client, "doc-1")
	if next.Token != again.Token {
		t.Fatalf("the frame after the settlement carries %s (version %s, unsettled %t), want the next change's %s: the settlement sent a frame",
			next.Token, countText(next.Version), next.Unsettled, again.Token)
	}
}

// An editor's join sends a frame with 1, its leave a frame
// with 0, each carrying the text read's token.
func TestADocumentViewSendsAFrameWhenItsEditorsChange(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An edited document", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireEditors(t, "the start", start.Editors, 0)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	joined := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor joining", joined.Editors, 1)
	requireDocumentState(t, "the frame of alice's editor joining", joined.Token, joined.Unsettled, joined.Version,
		readDocumentText(t, rig.handler, artifactID))

	editor.closeAndWait(t)
	left := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor leaving", left.Editors, 0)
	requireDocumentState(t, "the frame of alice's editor leaving", left.Token, left.Unsettled, left.Version,
		readDocumentText(t, rig.handler, artifactID))
}

// With a lost notice, every notice of an edit is dropped on the
// subscriber's process, and the watch's reread brings the frame at its deadline,
// documentViewReread after the read before it, which the row moves the watch's fake clock to.
func TestADocumentViewRereadsWhenANoticeIsLost(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A lost notice", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)

	dropped := rig.dropNotices(t, artifactID)
	rig.edit(t, artifactID, "Written while every notice is lost.\n")
	edited := readDocumentText(t, rig.handler, artifactID)
	rig.awaitDroppedNotice(t, artifactID, dropped, "the edit's notice")
	requireNoFrameUnread(t, client, "an edit whose every notice was lost, before the reread")

	rereads.Set(reread)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the reread's frame", frame.Token, frame.Unsettled, frame.Version, edited)
}

// Section 4.1's R1 (a lost notice): with no room resident and every notice dropped, a prune and a
// re-append leave the head's version number as it was over new text, as
// docs' TestColdReadSeesTheNewContentAfterPruneAndReappend makes them, and the reread, which
// compares the whole stamp (docs.DocumentStamp) and not the version alone, brings the frame with
// the new text read's token at its deadline.
func TestADocumentViewRereadsAPruneAndReappendAtOneHead(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A pruned document", "one")
	artifactID := issue.PrimaryArtifactID
	ctx := context.Background()
	if err := rig.documents.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict %s: %v", artifactID, err)
	}
	versioned := docs.NewPgVersioned(rig.database)
	appendProofUpdate(t, versioned, artifactID, storedHead(t, versioned, artifactID), 101, "two\n")
	head := storedHead(t, versioned, artifactID)

	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireDocumentState(t, "the start", start.Token, start.Unsettled, start.Version, readDocumentText(t, rig.handler, artifactID))
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)

	dropped := rig.dropNotices(t, artifactID)
	if err := versioned.PruneAfter(ctx, artifactID, head-1, nil); err != nil {
		t.Fatalf("prune %s to %d: %v", artifactID, head-1, err)
	}
	appendProofUpdate(t, versioned, artifactID, head-1, 202, "three\n")
	if again := storedHead(t, versioned, artifactID); again != head {
		t.Fatalf("the re-append left the head at %d, want %d, where it stood", again, head)
	}
	rig.awaitDroppedNotice(t, artifactID, dropped, "the prune's notice")
	reappended := readDocumentText(t, rig.handler, artifactID)
	if reappended.Token == start.Token || !strings.Contains(reappended.Markdown, "three") {
		t.Fatalf("the text read after the re-append = %q token %s, want three under a token other than %s", reappended.Markdown, reappended.Token, start.Token)
	}
	requireNoFrameUnread(t, client, "a prune and a re-append whose every notice was lost, before the reread")

	rereads.Set(reread)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the reread's frame", frame.Token, frame.Unsettled, frame.Version, reappended)
}

// residentEditHold is how long the resident-room row holds this process's appends of the room's
// browser updates (docs.Service.HoldRoomPersistence): past the row's steps from the keystroke to
// the reread's frame, which the row checks, and short of the service shutdown's drain at the row's
// end (docs.ShutdownDrainBudget), which waits for the held append and fails the shutdown when its
// budget ends first. The hold has no release: an append already waiting keeps the deadline it read.
const residentEditHold = 5 * time.Second

// An edit this process's resident room
// took and has not stored yet moves neither the document's stamp nor any notice, and the reread
// renders the text again because the room moved since its last render. Alice's editor types into
// the room while every notice of the document is dropped and the room's appends are held, the
// held append and the settlement (Settle an hour) both past the row; the text read answers the
// typed text, unsettled, at the stamp that stood before the keystroke; the row moves the watch's
// clock to its reread, and the reread's frame carries the typed text's token, before any append
// or settlement.
func TestADocumentViewRereadsAResidentRoomsUnstoredEdit(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A resident room's edit", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	ctx := context.Background()
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)
	editor := connectBrowserPeer(t, rig.documents, artifactID)
	joined := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor joining", joined.Editors, 1)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)
	stamp, err := rig.documents.DocumentStamp(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stamp of %s: %v", artifactID, err)
	}

	rig.dropNotices(t, artifactID)
	if err := rig.documents.HoldRoomPersistence(artifactID, residentEditHold); err != nil {
		t.Fatalf("hold the room's appends of %s: %v", artifactID, err)
	}
	editor.appendParagraph(t, "Typed into the resident room.")
	editor.barrier(t)
	typed := readDocumentText(t, rig.handler, artifactID)
	if !typed.Unsettled || typed.Token == joined.Token {
		t.Fatalf("the text read after the keystroke answers token %s unsettled %t, want the typed text, unsettled, under a token other than %s",
			typed.Token, typed.Unsettled, joined.Token)
	}
	requireStampStands(t, rig.documents, artifactID, stamp, "before the reread")
	requireNoFrameUnread(t, client, "a keystroke the room holds unstored, its every notice dropped, before the reread")

	rereads.Set(reread)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the reread's frame", frame.Token, frame.Unsettled, frame.Version, typed)
	requireEditors(t, "the reread's frame", frame.Editors, 1)
	requireStampStands(t, rig.documents, artifactID, stamp, "once the reread's frame came, so the room's mark and not the stamp brought it")
}

// requireStampStands fails unless artifactID's stamp is still stamp: the room's held append has
// not landed.
func requireStampStands(t *testing.T, documents *docs.Service, artifactID string, stamp docs.DocumentStamp, what string) {
	t.Helper()
	now, err := documents.DocumentStamp(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the stamp of %s: %v", artifactID, err)
	}
	if now != stamp {
		t.Fatalf("the stamp of %s moved from %+v to %+v %s: the room's held append landed (residentEditHold %v ran out)", artifactID, stamp, now, what, residentEditHold)
	}
}

// storedHead is the head of artifactID's stored history.
func storedHead(t *testing.T, versioned *docs.PgVersioned, artifactID string) persistence.Version {
	t.Helper()
	head, err := versioned.Head(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the head of %s: %v", artifactID, err)
	}
	return head
}

// appendProofUpdate appends to artifactID's stored history the update a writer of client's makes
// from the history's state at through to markdown's tree, as a room stores a browser's update.
func appendProofUpdate(t *testing.T, versioned *docs.PgVersioned, artifactID string, through persistence.Version, client crdt.ClientID, markdown string) {
	t.Helper()
	ctx := context.Background()
	state, err := versioned.MaterializeAt(ctx, artifactID, through)
	if err != nil {
		t.Fatalf("read the state of %s at %d: %v", artifactID, through, err)
	}
	doc := crdt.New(crdt.WithClientID(client))
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("open the state of %s at %d: %v", artifactID, through, err)
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	before := doc.StateVector()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write %q: %v", markdown, err)
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		t.Fatalf("append %q to %s: %v", markdown, artifactID, err)
	}
}

// State table row 13: the listener hub's LISTEN reconnecting wakes the watch, whose read sends a
// frame only for a change. A reconnect with nothing changed reads and sends nothing; an edit
// committed while the hub has no connection, whose notice reaches nobody, is read once the LISTEN
// stands again, and its frame is the subscription's next. No reread runs: the watch's clock is a
// fake the row never moves.
func TestADocumentViewReadsAgainAfterItsListenerReconnects(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A reconnecting listener", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)

	started := rig.reads.count(artifactID)
	rig.endDocumentListener(t)
	testwait.Receive(t, "the listener hub's LISTEN once it reconnected", rig.listening)
	rig.reads.awaitStarted(t, artifactID, started+1, "the watch's read once the listener reconnected")

	rig.listener.close()
	rig.endDocumentListener(t)
	rig.listener.awaitHeldDial(t)
	rig.edit(t, artifactID, "Written while the listener is down.\n")
	edited := readDocumentText(t, rig.handler, artifactID)
	requireNoFrameUnread(t, client, "an edit whose notice reached nobody, the listener being down")
	rig.listener.open()
	testwait.Receive(t, "the listener hub's LISTEN once its dial was let through", rig.listening)

	frame := awaitDocumentFrame(t, client, "doc-1")
	if frame.Token != edited.Token {
		t.Fatalf("doc-1's next frame carries %s, want the edit made while the listener was down (%s); a frame of the first reconnect, which changed nothing, would carry the start's %s",
			frame.Token, edited.Token, start.Token)
	}
	requireDocumentState(t, "the frame of the reconnect's read", frame.Token, frame.Unsettled, frame.Version, edited)
}

// State table row 14: the document's removal ends the subscription with an error frame
// ARTIFACT_TEXT_NOT_FOUND, the code the by-id text read answers a removed document with, and
// nothing after it, first with the removal's notice heard, then with no room resident and every
// notice of the document dropped, where the next reread ends it at its deadline. A document an
// earlier build's delete marked ends its subscription ARTIFACT_DELETED at the first read that
// finds the mark, and a new view of it is refused the same. The control subscription's frame of
// each later change comes with no frame of an ended sub before it.
func TestADocumentViewEndsWhenItsDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A removed document", "The control text.")
	control := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "control", control)

	removed := emptyDocument(t, rig.handler, issue.Key, "Removed.md")
	subscribeDocument(t, client, "removed", removed.ID)
	removedDocument(t, rig.handler, removed.ID)
	if refusal := awaitDocumentRefusal(t, client, "removed"); refusal.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the removal ended removed with %+v, want ARTIFACT_TEXT_NOT_FOUND", refusal)
	}
	if code := textReadRefusal(t, rig.handler, removed.ID); code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the text read of the removed document refuses %s, want ARTIFACT_TEXT_NOT_FOUND", code)
	}
	client.send(t, liveSubscribe("already-removed", documentView(removed.ID), ""))
	if refusal := awaitDocumentRefusal(t, client, "already-removed"); refusal.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("a new view of the removed document answered %+v, want ARTIFACT_TEXT_NOT_FOUND", refusal)
	}
	rig.edit(t, control, "A change after the removal.\n")
	if frame, changed := awaitDocumentFrame(t, client, "control"), readDocumentText(t, rig.handler, control); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}

	unheard := emptyDocument(t, rig.handler, issue.Key, "Unheard.md")
	subscribeDocument(t, client, "unheard", unheard.ID)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedCountAt(t, "the rereads of the control's watch and the unheard document's", reread, 2)
	if err := rig.documents.Evict(context.Background(), unheard.ID); err != nil {
		t.Fatalf("evict %s: %v", unheard.ID, err)
	}
	rig.dropNotices(t, unheard.ID)
	removedDocument(t, rig.handler, unheard.ID)
	requireNoFrameUnread(t, client, "a removal whose every notice was dropped, before the reread")
	rereads.Set(reread)
	if refusal := awaitDocumentRefusal(t, client, "unheard"); refusal.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the reread ended unheard with %+v, want ARTIFACT_TEXT_NOT_FOUND", refusal)
	}
	rig.edit(t, control, "A change after the unheard removal.\n")
	if frame, changed := awaitDocumentFrame(t, client, "control"), readDocumentText(t, rig.handler, control); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}

	marked := emptyDocument(t, rig.handler, issue.Key, "Marked.md")
	subscribeDocument(t, client, "marked", marked.ID)
	markDeleted(t, rig.database, marked.ID, 1)
	rig.wakeWatch(t, marked.ID)
	if refusal := awaitDocumentRefusal(t, client, "marked"); refusal.Code != apicode.ArtifactDeleted.V1Name() {
		t.Fatalf("the read that found the mark ended marked with %+v, want ARTIFACT_DELETED", refusal)
	}
	client.send(t, liveSubscribe("already-marked", documentView(marked.ID), ""))
	if refusal := awaitDocumentRefusal(t, client, "already-marked"); refusal.Code != apicode.ArtifactDeleted.V1Name() {
		t.Fatalf("a new view of the marked document answered %+v, want ARTIFACT_DELETED", refusal)
	}
	rig.edit(t, control, "A change after the mark.\n")
	if frame, changed := awaitDocumentFrame(t, client, "control"), readDocumentText(t, rig.handler, control); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}
}

// State table row 15: a read that fails, which is no answer about the document, sends nothing,
// and the next wake reads again and sends the change the failed read missed.
func TestADocumentViewSendsNothingForAFailedReread(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A failing read", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)

	rig.reads.fail(artifactID, errors.New("injected: the document view's read fails"))
	rig.edit(t, artifactID, "Written while the reads fail.\n")
	edited := readDocumentText(t, rig.handler, artifactID)
	rig.awaitWatchRead(t, artifactID, "the watch's failed read of the edit")
	requireNoFrameUnread(t, client, "a failed read")

	rig.reads.fail(artifactID, nil)
	rig.wakeWatch(t, artifactID)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the read after the failed one", frame.Token, frame.Unsettled, frame.Version, edited)
}

// The socket's writer and the watch's reads are each held
// by a server field only tests set. The count sent as 0 is read as 1, and doc-1 waits ready on the
// stream; the undo commits and its notice reaches the process, which wakes the watch, whose read is
// held. The writer is released and sends nothing, since a wake reached the watch after the read of
// 1; the read is released, reads 0, the count last sent, and sends nothing. The next frame is that
// of a later real change.
func TestADocumentViewSendsNoFrameForAChangeUndoneBeforeItsSend(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	issue := createInteractionIssue(t, rig.handler, "TEST", "An undone join", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireEditors(t, "the start", start.Editors, 0)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	awaitStreamed(t, socket, 1, "doc-1 ready once the watch read alice's editor")
	rig.awaitWatchRead(t, artifactID, "the watch's read of alice's editor")

	rig.reads.hold(artifactID)
	editor.closeAndWait(t)
	rig.awaitEditorCount(t, artifactID, 0, "alice's editor gone")
	rig.reads.awaitHeld(t, artifactID, "the watch's read the notice of alice's leave woke")

	writer.holdNext()
	writer.release()
	writer.waitHeld(t)
	requireNoFrameUnread(t, client, "the writer's turn at doc-1 once a wake reached its watch after the read of 1")

	rig.reads.release(artifactID)
	rig.awaitWatchRead(t, artifactID, "the watch's read of alice's leave")
	writer.release()
	requireNoFrameUnread(t, client, "the read of 0, the count last sent")

	rig.edit(t, artifactID, "A later real change.\n")
	later := readDocumentText(t, rig.handler, artifactID)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the later change", frame.Token, frame.Unsettled, frame.Version, later)
	requireEditors(t, "the frame of the later change", frame.Editors, 0)
}

// The socket's writer is held, the count is read as 1;
// the undo commits while its notice is held back at the process (the drop hook takes it); the
// writer is released and sends 1, the values as the process last read them; the notice is let
// through, but it was dropped, so the reread brings the undo as its own frame, 0, at its deadline.
func TestADocumentViewSendsTheUndoAsItsOwnFrameWhenItsNoticeComesLate(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	issue := createInteractionIssue(t, rig.handler, "TEST", "A late undo", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireEditors(t, "the start", start.Editors, 0)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	awaitStreamed(t, socket, 1, "doc-1 ready once the watch read alice's editor")
	rig.awaitWatchRead(t, artifactID, "the watch's read of alice's editor")

	dropped := rig.dropNotices(t, artifactID)
	editor.closeAndWait(t)
	rig.awaitEditorCount(t, artifactID, 0, "alice's editor gone")
	rig.awaitDroppedNotice(t, artifactID, dropped, "the notice of alice's leave")

	writer.release()
	one := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame the released writer sent", one.Editors, 1)
	if one.Token != start.Token {
		t.Fatalf("the frame the released writer sent carries %s, want the start's %s", one.Token, start.Token)
	}

	rig.passNotices(t, artifactID)
	requireNoFrameUnread(t, client, "the undo's notice let through after it was dropped, before the reread")
	rereads.Set(reread)
	zero := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the reread's frame of the undo", zero.Editors, 0)
}

// State table row 16: two changes while the socket is behind send one frame, with the newest
// state. The writer held, the first change marks doc-1 ready once on the stream; the second
// writes the newer state into its slot and queues nothing more; the released writer sends the
// newest state alone, and the next frame is a third change's.
func TestADocumentViewSendsTheNewestStateToASocketBehind(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	issue := createInteractionIssue(t, rig.handler, "TEST", "A socket behind", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)

	rig.edit(t, artifactID, "The first change.\n")
	awaitStreamed(t, socket, 1, "doc-1 ready once the watch read the first change")
	rig.edit(t, artifactID, "The second change.\n")
	newest := readDocumentText(t, rig.handler, artifactID)
	rig.awaitWatchRead(t, artifactID, "the watch's read of the second change")
	if queued := len(socket.stream); queued != 1 {
		t.Fatalf("the stream queue holds %d entries once the watch read both changes, want doc-1's one: a subscription queues no frame value, it marks itself ready once", queued)
	}

	writer.release()
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the one frame of the two changes", frame.Token, frame.Unsettled, frame.Version, newest)

	rig.edit(t, artifactID, "The third change.\n")
	third := readDocumentText(t, rig.handler, artifactID)
	if next := awaitDocumentFrame(t, client, "doc-1"); next.Token != third.Token {
		t.Fatalf("the frame after the newest carries %s, want the third change's %s: the two changes sent a second frame", next.Token, third.Token)
	}
}

// State table row 17: an unsubscribed sub is sent nothing more, and a document's watch ends with
// its last subscription. Two subs of one document share one watch: one reread armed for it beside
// the control document's. With one unsubscribed the other still gets the document's frames; with
// both unsubscribed the watch's reread is disarmed, and the control subscription's frame of a
// change comes with no frame of either before it.
func TestADocumentViewUnsubscribedSendsNothingMore(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An unsubscribed view", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	control := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "control.md", "The control text.\n").Artifact.ID
	client := rig.dial(t)
	subscribeDocument(t, client, "a", artifactID)
	subscribeDocument(t, client, "a2", artifactID)
	subscribeDocument(t, client, "control", control)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedCountAt(t, "the rereads of the two watched documents", reread, 2)
	if armed := rereads.Armed(); len(armed) != 2 {
		t.Fatalf("%d rereads armed for two documents, %v; want one watch for each: a and a2 share one", len(armed), armed)
	}

	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "a"})
	rig.edit(t, artifactID, "Seen by a2 alone.\n")
	seen := readDocumentText(t, rig.handler, artifactID)
	if frame := awaitDocumentFrame(t, client, "a2"); frame.Token != seen.Token {
		t.Fatalf("a2's frame carries %s, want %s", frame.Token, seen.Token)
	}

	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "a2"})
	waitUntil(t, "the document's watch to end with its last subscription, disarming its reread", func() bool {
		return len(rereads.Armed()) == 1
	})
	rig.edit(t, artifactID, "Seen by nobody.\n")
	rig.edit(t, control, "Seen by the control.\n")
	changed := readDocumentText(t, rig.handler, control)
	if frame := awaitDocumentFrame(t, client, "control"); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}
}

// State table row 18: an edit that commits while the view starts is in the start or in a frame
// after it. Rounds of a subscribe racing an API edit, with no reread to repair a missed notice
// (the watch's clock is a fake the row never moves); then the first read of a fresh watch held at
// its head while an edit commits.
func TestADocumentViewMissesNoChangeThatRacesItsStart(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A racing start", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	held := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "held.md", "The held text.\n").Artifact.ID
	client := rig.dial(t)
	var edits sync.WaitGroup
	testcleanup.Add(t, edits.Wait)

	const rounds = 8
	for round := range rounds {
		sub := "race-" + strconv.Itoa(round)
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
			insertAtEnd(fmt.Sprintf("Round %d.\n", round)), "alice")
		edited := make(chan *httptest.ResponseRecorder, 1)
		edits.Add(1)
		go func() {
			defer edits.Done()
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			edited <- response
		}()
		client.send(t, liveSubscribe(sub, documentView(artifactID), ""))
		start := awaitDocumentStart(t, client, sub)
		if response := testwait.Receive(t, "the edit of round "+strconv.Itoa(round), edited); response.Code != http.StatusOK {
			t.Fatalf("round %d's edit: status=%d body=%s", round, response.Code, response.Body.String())
		}
		after := readDocumentText(t, rig.handler, artifactID)
		if start.Token != after.Token {
			if frame := awaitDocumentFrame(t, client, sub); frame.Token != after.Token {
				t.Fatalf("round %d: %s started at %s and its next frame carries %s, want the edit's %s", round, sub, start.Token, frame.Token, after.Token)
			}
		}
		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: sub})
	}

	rig.reads.hold(held)
	client.send(t, liveSubscribe("held", documentView(held), ""))
	rig.reads.awaitHeld(t, held, "the first read of the held document's watch")
	rig.edit(t, held, "Written while the first read waits.\n")
	after := readDocumentText(t, rig.handler, held)
	rig.reads.release(held)
	if start := awaitDocumentStart(t, client, "held"); start.Token != after.Token {
		if frame := awaitDocumentFrame(t, client, "held"); frame.Token != after.Token {
			t.Fatalf("held started at %s and its next frame carries %s, want the edit's %s", start.Token, frame.Token, after.Token)
		}
	}
}

// Section 4.2, "Every refusal of the view": each state-table row that refuses reads a code
// contracts.LiveDocumentRefusalCodes holds: rows 2 to 5 at the subscribe, and row 14 once the
// document is removed and once an earlier build's delete mark is found on it.
func TestADocumentViewRefusesOnlyWithItsContractCodes(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "The contract's codes", "The control text.")
	control := issue.PrimaryArtifactID
	file := uploadVersions(t, rig.handler, "/api/v1/issues/"+issue.Key, "data.bin", "application/octet-stream", []byte("not a document")).ID
	newer := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "newer.md", "before\n").Artifact.ID
	if err := rig.documents.InjectUnknownElementForTest(context.Background(), newer); err != nil {
		t.Fatalf("write an element this build does not know into %s: %v", newer, err)
	}
	client := rig.dial(t)
	subscribeDocument(t, client, "control", control)

	codes := map[string]string{}
	for _, refusal := range []struct{ row, sub, artifactID, resume string }{
		{"row 2, an id no artifact holds", "missing", uuid.NewString(), ""},
		{"row 2, a string that is no id", "no-id", "not-an-id", ""},
		{"row 3, a file", "file", file, ""},
		{"row 4, a resume", "resume", control, `{"since":"1"}`},
		{"row 5, a document the service cannot read", "newer", newer, ""},
	} {
		client.send(t, liveSubscribe(refusal.sub, documentView(refusal.artifactID), refusal.resume))
		codes[refusal.row] = awaitDocumentRefusal(t, client, refusal.sub).Code
	}
	removed := emptyDocument(t, rig.handler, issue.Key, "Removed.md")
	subscribeDocument(t, client, "removed", removed.ID)
	removedDocument(t, rig.handler, removed.ID)
	codes["row 14, the document removed"] = awaitDocumentRefusal(t, client, "removed").Code
	marked := emptyDocument(t, rig.handler, issue.Key, "Marked.md")
	subscribeDocument(t, client, "marked", marked.ID)
	markDeleted(t, rig.database, marked.ID, 1)
	rig.wakeWatch(t, marked.ID)
	codes["row 14, the document an earlier build's delete marked"] = awaitDocumentRefusal(t, client, "marked").Code

	for row, code := range codes {
		if !slices.Contains(contracts.LiveDocumentRefusalCodes, code) {
			t.Errorf("%s refuses %s, which contracts.LiveDocumentRefusalCodes %v does not hold", row, code, contracts.LiveDocumentRefusalCodes)
		}
	}
}
