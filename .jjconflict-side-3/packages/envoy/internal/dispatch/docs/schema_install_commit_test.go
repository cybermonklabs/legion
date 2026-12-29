package docs

import (
	"bytes"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type commitNotePaths struct{ whole, spliced uint64 }

func commitNotePathsOf(service *Service) commitNotePaths {
	return commitNotePaths{whole: service.renderPaths.noteRendered.Load(), spliced: service.renderPaths.noteIncremental.Load()}
}

// After an install that respells the callouts, the first browser commit beside them renders the
// document whole under the installed schema, once, and the next one splices onto that rendering.
// The first leaves the document's text as it was and changes no content, as such a commit does
// with no install before it; the second changes it. A read after both answers the installed
// schema's whole rendering.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABrowserCommitThatKeepsTheTextAfterARuntimeSchemaInstallChangesNoContent(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	service, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	tree, err := service.liveTree(room)
	if err != nil {
		t.Fatalf("read the room's tree before the install: %v", err)
	}
	before := wholeSchemaInstallReading(t, "before the install", tree)
	installCreatableCalloutKind(t, service, database)
	requireInstallRespellsCallouts(t, tree, before)

	notes := make(chan []byte, 8)
	service.OnCommitNoteForTest(func(room string, note []byte) {
		if room == id {
			notes <- bytes.Clone(note)
		}
	})
	testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
	commit := func(stage string, edit func(tx *crdt.Transaction, outside *crdt.YXmlText)) (commitNoteJSON, commitNotePaths) {
		t.Helper()
		paths := commitNotePathsOf(service)
		peer.sync()
		outside := peer.text("Outside paragraph")
		peer.send(func(tx *crdt.Transaction) { edit(tx, outside) })
		note, err := decodeCommitNote(testwait.Receive(t, "the note of "+stage, notes))
		if err != nil {
			t.Fatal(err)
		}
		if len(note.Touched) == 0 {
			t.Fatalf("%s touched no block, so it proves nothing: %+v", stage, note)
		}
		after := commitNotePathsOf(service)
		return note, commitNotePaths{whole: after.whole - paths.whole, spliced: after.spliced - paths.spliced}
	}

	note, paths := commit("the commit that keeps the text", func(tx *crdt.Transaction, outside *crdt.YXmlText) {
		outside.Insert(tx, 0, "x", nil)
		outside.Delete(tx, 0, 1)
	})
	if note.ContentChanged {
		t.Errorf("the browser's commit that keeps the text after the install changed content: %+v", note)
	}
	if paths != (commitNotePaths{whole: 1}) {
		t.Errorf("the first commit after the install rendered whole %d times and spliced %d times, want one whole render and no splice", paths.whole, paths.spliced)
	}

	note, paths = commit("the commit that changes the text", func(tx *crdt.Transaction, outside *crdt.YXmlText) {
		outside.Insert(tx, len("Outside paragraph"), ", edited by a browser", nil)
	})
	if !note.ContentChanged {
		t.Errorf("the browser's commit that changes the text after the install changed no content: %+v", note)
	}
	if paths != (commitNotePaths{spliced: 1}) {
		t.Errorf("the second commit after the install rendered whole %d times and spliced %d times, want one splice and no whole render", paths.whole, paths.spliced)
	}
	waitForLandedAppends(t, service, id)
	requireResidentInstallReading(t, service, id, "a read after the two commits", room)
}
