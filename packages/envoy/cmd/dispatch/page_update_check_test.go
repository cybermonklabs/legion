package main

// What the multiprocess rows of page_update_check_multiprocess_test.go and the two-build rows of
// twobuild_page_update_check_test.go share: the hand-made page updates they send, the reads of a
// document's stored rows and of its real stored load, the comparison of two documents, the
// refusal lines and the build logging. The updates are written straight into Yjs, as a defective
// or hand-made client can write them, never through pmdoc.Update, which validates the tree first.
//
// This file carries no build constraint, so both suites compile it; it holds no test. A helper
// only one suite calls stays in that suite's file.

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkedPageSeed is the document every refusal row starts from: a paragraph, a requirement and a
// check, the typed blocks the rows insert into.
const checkedPageSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n:::check{#check}\nChecked.\n:::\n"

// checkedPageTableSeed is a valid table with one header row and two body rows, for the concurrent
// row-deletion rows: deleting either body row leaves a valid table, and deleting both breaks the
// read's count rule.
const checkedPageTableSeed = "| Header |\n| ------ |\n| First |\n| Second |\n"

// The Yjs clients of the hand-made updates. checkedPageInvalidClient writes every update the
// schema never admits, from clock 0, so a refusal names it with clock 0 (but for the depth row,
// whose first refused item stands further in, checkedPageDepthClock).
const (
	checkedPageInvalidClient     crdt.ClientID = 73002
	checkedPagePredecessorClient crdt.ClientID = 73001
	checkedPageValidClient       crdt.ClientID = 73003
	checkedPageControlClient     crdt.ClientID = 73009
)

// The two refusal lines the server writes: at a page update's own apply, with the connection, and
// at the landing of a page update's parked part, which names the Yjs client that sent the part.
const (
	checkedPageImmediateLog = "dispatch: refuse a page's document update that inserts what the Proof schema never admits"
	checkedPageParkedLog    = "dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits"
)

// checkedPageValidPart is the text the mixed frame's valid part appends to the first paragraph,
// and checkedPagePredecessorText the text of the requirement the predecessor P creates.
const (
	checkedPageValidPart       = " independent valid part"
	checkedPagePredecessorText = "Predecessor."
)

// checkedPageParkedChild is the element the parked update puts into the predecessor's requirement:
// a bare list item, which stands outside every rule of a requirement, its wider content rule
// included, so no version admits it there.
const checkedPageParkedChild = "list_item"

// checkedPageLogBuild records which build p runs: its /healthz answer, which carries the commit a
// stamped build reports.
func checkedPageLogBuild(t *testing.T, label string, p *dispatchProcess) {
	t.Helper()
	t.Logf("%s /healthz: %s", label, strings.TrimSpace(string(p.call(t, http.MethodGet, "/healthz", "", http.StatusOK))))
}

// ───── the hand-made updates ─────────────────────────────────────────────────

// checkedPageCopy is a document of client holding state, which the test destroys at its end.
func checkedPageCopy(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(client))
	t.Cleanup(doc.Destroy)
	checkedPageApply(t, doc, state)
	return doc
}

// checkedPageApply applies each update to doc as a remote apply, unchecked.
func checkedPageApply(t *testing.T, doc *crdt.Doc, updates ...[]byte) {
	t.Helper()
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply an update of %d bytes: %v", len(update), err)
		}
	}
}

// checkedPageElement is the first element of type typ in doc's tree, depth first.
func checkedPageElement(t *testing.T, doc *crdt.Doc, typ string) *crdt.YXmlElement {
	t.Helper()
	var find func(*crdt.YXmlFragment) *crdt.YXmlElement
	find = func(parent *crdt.YXmlFragment) *crdt.YXmlElement {
		for _, child := range parent.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				continue
			}
			if element.NodeName == typ {
				return element
			}
			if found := find(&element.YXmlFragment); found != nil {
				return found
			}
		}
		return nil
	}
	element := find(doc.GetXmlFragment("prosemirror"))
	if element == nil {
		t.Fatalf("the document holds no %s: %s", typ, doc.GetXmlFragment("prosemirror").ToXML())
	}
	return element
}

// checkedPageChild appends an empty element of type child to the first element of type parent.
func checkedPageChild(t *testing.T, doc *crdt.Doc, parent, child string) []byte {
	t.Helper()
	element := checkedPageElement(t, doc, parent)
	return docspeer.Transact(doc, func(txn *crdt.Transaction) {
		element.InsertElement(txn, element.Len(), crdt.NewYXmlElement(child))
	})
}

// checkedPageParking is a page edit U that parks on an edit P the room lacks. P creates a
// requirement with a paragraph; invalid, by checkedPageInvalidClient, puts checkedPageParkedChild
// in that requirement, which the room's check refuses, and so needs P to integrate. valid, by
// another client, appends checkedPageValidPart to the base's first text, which integrates at once,
// and mixed is valid and invalid in one update: the mixed frame.
type checkedPageParking struct {
	predecessor, invalid, valid, mixed []byte
}

// checkedPageParked builds the parked edits from base, a state the room holds, and checks the
// missing-predecessor state they need: the list item integrates with P and without it parks.
func checkedPageParked(t *testing.T, base []byte) checkedPageParking {
	t.Helper()
	writer := checkedPageCopy(t, base, checkedPagePredecessorClient)
	fragment := writer.GetXmlFragment("prosemirror")
	requirement := crdt.NewYXmlElement("requirement")
	predecessor := docspeer.Transact(writer, func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, fragment.Len(), requirement)
		requirement.SetAttribute(txn, pmdoc.BlockIDAttr, "parked-requirement")
		paragraph := crdt.NewYXmlElement("paragraph")
		requirement.InsertElement(txn, 0, paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, checkedPagePredecessorText, nil)
	})
	invalidWriter := checkedPageCopy(t, crdt.EncodeStateAsUpdateV1(writer, nil), checkedPageInvalidClient)
	children := invalidWriter.GetXmlFragment("prosemirror").Children()
	target, ok := children[len(children)-1].(*crdt.YXmlElement)
	if !ok || target.NodeName != "requirement" {
		t.Fatalf("the predecessor's requirement is not the document's last block: %s", invalidWriter.GetXmlFragment("prosemirror").ToXML())
	}
	invalid := docspeer.Transact(invalidWriter, func(txn *crdt.Transaction) {
		target.InsertElement(txn, target.Len(), crdt.NewYXmlElement(checkedPageParkedChild))
	})
	validWriter := checkedPageCopy(t, base, checkedPageValidClient)
	text := crafted.FirstText(validWriter.GetXmlFragment("prosemirror"))
	valid := docspeer.Transact(validWriter, func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), checkedPageValidPart, nil) })
	mixed, err := crdt.MergeUpdatesV1(valid, invalid)
	if err != nil {
		t.Fatalf("merge the mixed frame: %v", err)
	}
	parked := checkedPageCopy(t, base, checkedPageControlClient)
	checkedPageApply(t, parked, mixed)
	if xml := parked.GetXmlFragment("prosemirror").ToXML(); strings.Contains(xml, checkedPageParkedChild) || !strings.Contains(xml, checkedPageValidPart) {
		t.Fatalf("without P the mixed frame should integrate its valid part alone: %s", xml)
	}
	checkedPageApply(t, parked, predecessor)
	if xml := parked.GetXmlFragment("prosemirror").ToXML(); !strings.Contains(xml, checkedPageParkedChild) {
		t.Fatalf("with P the unchecked apply should land the list item: %s", xml)
	}
	return checkedPageParking{predecessor: predecessor, invalid: invalid, valid: valid, mixed: mixed}
}

// checkedPageBuildRowDeletions builds from state, a table with one header row and two body rows,
// two updates by two clients, one deleting the first body row and one deleting the second, asserts
// that each alone leaves the document valid and that their merge breaks validation, and returns
// the updates and the merged document.
func checkedPageBuildRowDeletions(t *testing.T, state []byte) ([][]byte, *crdt.Doc) {
	t.Helper()
	var updates [][]byte
	for row := range 2 {
		writer := checkedPageCopy(t, state, crdt.ClientID(73200+row))
		table := checkedPageElement(t, writer, "table")
		updates = append(updates, docspeer.Transact(writer, func(txn *crdt.Transaction) { table.Delete(txn, row+1, 1) }))
		tree, err := pmdoc.Read(writer.GetXmlFragment("prosemirror"))
		if err == nil {
			err = tree.Validate()
		}
		if err != nil {
			t.Fatalf("the deletion of body row %d alone leaves the document invalid: %v", row+1, err)
		}
	}
	merged := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, merged, updates...)
	if tree, err := pmdoc.Read(merged.GetXmlFragment("prosemirror")); err == nil && tree.Validate() == nil {
		t.Fatal("the merged deletions still pass schema validation, want a count-rule break")
	}
	return updates, merged
}

// ───── documents compared ────────────────────────────────────────────────────

// checkedPageDifference is how got differs from want, or "" when it does not: the clocks each
// holds integrated, the deletions, and the tree. Two documents that integrated the same items and
// deletions hold the same content whatever the order and the frames that brought them, which bytes
// re-encoded from each need not show. Parked structs are left out: an unguarded build's state
// answer carries them, and they are not content until they integrate.
func checkedPageDifference(got, want *crdt.Doc) string {
	var differences []string
	if gotClocks, wantClocks := got.StateVector(), want.StateVector(); !maps.Equal(gotClocks, wantClocks) {
		differences = append(differences, fmt.Sprintf("integrated clocks %v, want %v", gotClocks, wantClocks))
	}
	gotDeleted, wantDeleted := crdt.DeleteSetFromDoc(got), crdt.DeleteSetFromDoc(want)
	clients := append(gotDeleted.Clients(), wantDeleted.Clients()...)
	slices.Sort(clients)
	for _, client := range slices.Compact(clients) {
		if g, w := gotDeleted.Ranges(client), wantDeleted.Ranges(client); !slices.Equal(g, w) {
			differences = append(differences, fmt.Sprintf("client %d's deletions %v, want %v", client, g, w))
		}
	}
	if g, w := got.GetXmlFragment("prosemirror").ToXML(), want.GetXmlFragment("prosemirror").ToXML(); g != w {
		differences = append(differences, fmt.Sprintf("tree\n%s\nwant\n%s", g, w))
	}
	return strings.Join(differences, "; ")
}

// requireCheckedPageSame fails the test when got differs from want (checkedPageDifference).
func requireCheckedPageSame(t *testing.T, got, want *crdt.Doc, where string) {
	t.Helper()
	if difference := checkedPageDifference(got, want); difference != "" {
		t.Fatalf("%s differs from what the case leaves: %s", where, difference)
	}
}

// awaitCheckedPageDoc waits until doc, a page's copy that the room's frames still reach, holds at
// least every clock and every deletion want holds, or a client want lacks, and then requires it to
// be want: a room of the other process, or a page there, catches up after the case's last answer.
// A deletion moves no clock, so an edit that only deletes is waited for by its deletions.
func awaitCheckedPageDoc(t *testing.T, doc, want *crdt.Doc, where string) {
	t.Helper()
	testwait.Until(t, where+" to hold every edit of the case", func() (string, bool) {
		return checkedPageCaughtUp(doc, want)
	})
	requireCheckedPageSame(t, doc, want, where)
}

// checkedPageCaughtUp says whether doc holds every clock and every deletion want holds, and is
// done once it does or once it holds a client want lacks, which no later frame takes back.
func checkedPageCaughtUp(doc, want *crdt.Doc) (string, bool) {
	got, wantClocks := doc.StateVector(), want.StateVector()
	for client, clock := range got {
		if _, ok := wantClocks[client]; !ok && clock > 0 {
			return fmt.Sprintf("holds client %d, which the case never leaves", client), true
		}
	}
	for client, clock := range wantClocks {
		if got[client] < clock {
			return fmt.Sprintf("holds clocks %v, want at least %v", got, wantClocks), false
		}
	}
	gotDeleted, wantDeleted := crdt.DeleteSetFromDoc(doc), crdt.DeleteSetFromDoc(want)
	for _, client := range wantDeleted.Clients() {
		for _, span := range wantDeleted.Ranges(client) {
			for clock := span.Clock; clock < span.Clock+span.Len; clock++ {
				if !gotDeleted.Has(client, clock) {
					return fmt.Sprintf("lacks client %d's deletion at clock %d", client, clock), false
				}
			}
		}
	}
	return "caught up", true
}

// ───── the store ─────────────────────────────────────────────────────────────

// checkedPageRow is one doc_updates row of a document.
type checkedPageRow struct {
	version int64
	update  []byte
}

// checkedPageRows is every doc_updates row of the document, by version.
func checkedPageRows(t *testing.T, db *store.Store, id string) []checkedPageRow {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select version, update from doc_updates where artifact_id = $1 order by version`, id)
	if err != nil {
		t.Fatalf("read the document's stored rows: %v", err)
	}
	defer rows.Close()
	var stored []checkedPageRow
	for rows.Next() {
		var row checkedPageRow
		if err := rows.Scan(&row.version, &row.update); err != nil {
			t.Fatalf("read a stored row: %v", err)
		}
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document's stored rows: %v", err)
	}
	return stored
}

// logCheckedPageRows is checkedPageRows, each row logged with its bytes under when.
func logCheckedPageRows(t *testing.T, db *store.Store, id, when string) []checkedPageRow {
	t.Helper()
	stored := checkedPageRows(t, db, id)
	t.Logf("document %s %s: %d stored rows", id, when, len(stored))
	for _, row := range stored {
		t.Logf("  version %d: %x", row.version, row.update)
	}
	return stored
}

// checkedPageHasClient is whether update holds a struct client inserted.
func checkedPageHasClient(t *testing.T, update []byte, client crdt.ClientID) bool {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatalf("read the inserted IDs of a stored row: %v", err)
	}
	return len(ids.Inserts.Ranges(client)) > 0
}

// checkedPageStoredHolds is whether any stored row of the document holds a struct client inserted.
func checkedPageStoredHolds(t *testing.T, db *store.Store, id string, client crdt.ClientID) bool {
	t.Helper()
	for _, row := range checkedPageRows(t, db, id) {
		if checkedPageHasClient(t, row.update, client) {
			return true
		}
	}
	return false
}

// checkedPageStored is the document a room of this tree loads from the store now: the real load,
// docs.PgVersioned.Load, which reads the stored markers with the rows, applied to a new document.
// A raw fold of the rows (storedText) would integrate what the markers keep apart.
func checkedPageStored(t *testing.T, db *store.Store, id string) *crdt.Doc {
	t.Helper()
	loaded, err := docs.NewPgVersioned(db).Load(context.Background(), id)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	return checkedPageCopy(t, loaded.Update, checkedPageControlClient)
}

// ───── pages and the API ─────────────────────────────────────────────────────

// checkedPageRoom connects a writable page to the document on p, and returns once the room has
// sent it the document. The page sends its token as the editor's provider does: a socket joins its
// room read-only, and the answer to its token is what makes it writable (docs'
// Service.authorizeSchemaVersion).
func checkedPageRoom(t *testing.T, p *dispatchProcess, id string) *docstest.Peer {
	t.Helper()
	page := docstest.Dial(t, p.documentURL(id), asUser(dispatchTestLogin), id, crdt.New())
	if _, err := page.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate the page: %v", err)
	}
	testwait.Receive(t, "the room to send the page the document", page.Answers)
	return page
}

// checkedPageRoomDoc is the room's document as the room sends it to page now, read into a
// document of its own: an answer the room sends after every frame page sent before it.
func checkedPageRoomDoc(t *testing.T, page *docstest.Peer) *crdt.Doc {
	t.Helper()
	if err := page.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	doc, err := docspeer.AnswerDoc(testwait.Receive(t, "the room's document", page.Answers))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(doc.Destroy)
	return doc
}

// requireCheckedPageOpenPeer fails the test unless page's socket is open once the room has
// answered an ask for the document sent after every frame before it. The room reads a socket's
// frames in order, so a frame before the ask that ends the socket ends it before the answer.
func requireCheckedPageOpenPeer(t *testing.T, page *docstest.Peer, who string) {
	t.Helper()
	if err := page.AskForDocument(); err != nil {
		t.Fatalf("ask the room for the document on %s's socket: %v", who, err)
	}
	answered := testwait.Until(t, "the room to answer "+who+"'s ask for the document, or its socket to end", func() (bool, bool) {
		select {
		case <-page.Answers:
			return true, true
		default:
		}
		select {
		case <-page.Ended:
			return false, true
		default:
			return false, false
		}
	})
	if !answered {
		t.Fatalf("%s's socket ended: %s", who, page.Ending())
	}
}

// checkedPageAPI is the status of GET /api/v1/artifacts/{id}/text on p and its markdown, or its
// error code when it answers otherwise.
func checkedPageAPI(t *testing.T, p *dispatchProcess, id string) (int, string) {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/text", "", asReaderOfAsks(dispatchTestLogin))
	if answer.status != http.StatusOK {
		return answer.status, answer.code()
	}
	return answer.status, p.documentText(t, id)
}

// checkedPageRefusalLines is every refusal line p wrote for the document.
func checkedPageRefusalLines(p *dispatchProcess, id string) []string {
	return append(p.logLines(checkedPageImmediateLog, "room="+id), p.logLines(checkedPageParkedLog, "room="+id)...)
}

// requireNoCheckedPageRefusal fails the test when any of processes logged a refusal for the
// document.
func requireNoCheckedPageRefusal(t *testing.T, id string, processes ...*dispatchProcess) {
	t.Helper()
	for _, p := range processes {
		if lines := checkedPageRefusalLines(p, id); len(lines) > 0 {
			t.Fatalf("a process logged a refusal for document %s: %q", id, lines)
		}
	}
}

// checkedPageOneLog waits for a line holding message for the document on any of processes and
// requires it to be the one such line on them all, naming the room and the invalid client, with an
// error, and holding cause, which the line's error or its block, type and inserted attributes
// name.
func checkedPageOneLog(t *testing.T, id, message, cause string, processes ...*dispatchProcess) map[string]string {
	t.Helper()
	lines := testwait.Until(t, "a process to log the refusal", func() ([]string, bool) {
		var lines []string
		for _, p := range processes {
			lines = append(lines, p.logLines(message, "room="+id)...)
		}
		return lines, len(lines) > 0
	})
	if len(lines) != 1 {
		t.Fatalf("the processes logged the refusal %d times, want once: %q", len(lines), lines)
	}
	fields := logAttributes(lines[0])
	if fields["room"] != id || fields["client"] != strconv.FormatUint(uint64(checkedPageInvalidClient), 10) || fields["error"] == "" || !strings.Contains(lines[0], cause) {
		t.Fatalf("the refusal line names room %q, client %q and error %q, want room %s, the invalid part's client %d, an error and a cause naming %q: %s",
			fields["room"], fields["client"], fields["error"], id, checkedPageInvalidClient, cause, lines[0])
	}
	t.Logf("the refusal line: %s", lines[0])
	return fields
}
