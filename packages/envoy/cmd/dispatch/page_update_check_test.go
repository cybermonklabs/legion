package main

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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const checkedPageSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n:::check{#check}\nChecked.\n:::\n"

const checkedPageTableSeed = "| Header |\n| ------ |\n| First |\n| Second |\n"

const (
	checkedPageInvalidClient     crdt.ClientID = 73002
	checkedPagePredecessorClient crdt.ClientID = 73001
	checkedPageValidClient       crdt.ClientID = 73003
	checkedPageControlClient     crdt.ClientID = 73009
)

const (
	checkedPageImmediateLog = "dispatch: refuse a page's document update that inserts what the Proof schema never admits"
	checkedPageParkedLog    = "dispatch: refuse a parked part of a page's document update that inserts what the Proof schema never admits"
)

const (
	checkedPageValidPart       = " independent valid part"
	checkedPagePredecessorText = "Predecessor."
)

func checkedPageLogBuild(t *testing.T, label string, p *dispatchProcess) {
	t.Helper()
	t.Logf("%s /healthz: %s", label, strings.TrimSpace(string(p.call(t, http.MethodGet, "/healthz", "", http.StatusOK))))
}

func checkedPageCopy(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(client))
	t.Cleanup(doc.Destroy)
	checkedPageApply(t, doc, state)
	return doc
}

func checkedPageApply(t *testing.T, doc *crdt.Doc, updates ...[]byte) {
	t.Helper()
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply an update of %d bytes: %v", len(update), err)
		}
	}
}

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

func checkedPageChild(t *testing.T, doc *crdt.Doc, parent, child string) []byte {
	t.Helper()
	element := checkedPageElement(t, doc, parent)
	return docspeer.Transact(doc, func(txn *crdt.Transaction) {
		element.InsertElement(txn, element.Len(), crdt.NewYXmlElement(child))
	})
}

type checkedPageParking struct {
	predecessor, invalid, valid, mixed []byte
}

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
		target.InsertElement(txn, target.Len(), crdt.NewYXmlElement("bullet_list"))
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
	if xml := parked.GetXmlFragment("prosemirror").ToXML(); strings.Contains(xml, "bullet_list") || !strings.Contains(xml, checkedPageValidPart) {
		t.Fatalf("without P the mixed frame should integrate its valid part alone: %s", xml)
	}
	checkedPageApply(t, parked, predecessor)
	if xml := parked.GetXmlFragment("prosemirror").ToXML(); !strings.Contains(xml, "bullet_list") {
		t.Fatalf("with P the unchecked apply should land the list: %s", xml)
	}
	return checkedPageParking{predecessor: predecessor, invalid: invalid, valid: valid, mixed: mixed}
}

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

func requireCheckedPageSame(t *testing.T, got, want *crdt.Doc, where string) {
	t.Helper()
	if difference := checkedPageDifference(got, want); difference != "" {
		t.Fatalf("%s differs from what the case leaves: %s", where, difference)
	}
}

func awaitCheckedPageDoc(t *testing.T, doc, want *crdt.Doc, where string) {
	t.Helper()
	testwait.Until(t, where+" to hold every edit of the case", func() (string, bool) {
		return checkedPageCaughtUp(doc, want)
	})
	requireCheckedPageSame(t, doc, want, where)
}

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

type checkedPageRow struct {
	version int64
	update  []byte
}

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

func logCheckedPageRows(t *testing.T, db *store.Store, id, when string) []checkedPageRow {
	t.Helper()
	stored := checkedPageRows(t, db, id)
	t.Logf("document %s %s: %d stored rows", id, when, len(stored))
	for _, row := range stored {
		t.Logf("  version %d: %x", row.version, row.update)
	}
	return stored
}

func checkedPageHasClient(t *testing.T, update []byte, client crdt.ClientID) bool {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatalf("read the inserted IDs of a stored row: %v", err)
	}
	return len(ids.Inserts.Ranges(client)) > 0
}

func checkedPageStoredHolds(t *testing.T, db *store.Store, id string, client crdt.ClientID) bool {
	t.Helper()
	for _, row := range checkedPageRows(t, db, id) {
		if checkedPageHasClient(t, row.update, client) {
			return true
		}
	}
	return false
}

func checkedPageStored(t *testing.T, db *store.Store, id string) *crdt.Doc {
	t.Helper()
	loaded, err := docs.NewPgVersioned(db).Load(context.Background(), id)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	return checkedPageCopy(t, loaded.Update, checkedPageControlClient)
}

func checkedPageRoom(t *testing.T, p *dispatchProcess, id string) *docstest.Peer {
	t.Helper()
	return checkedPageRoomAt(t, p.documentURL(id), strconv.Itoa(pmdoc.SchemaVersion()), id)
}

func checkedPageRoomAt(t *testing.T, address, token, id string) *docstest.Peer {
	t.Helper()
	page := docstest.Dial(t, address, asUser(dispatchTestLogin), id, crdt.New())
	if _, err := page.AwaitAuthentication(t, token); err != nil {
		t.Fatalf("authenticate the page: %v", err)
	}
	testwait.Receive(t, "the room to send the page the document", page.Answers)
	return page
}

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

func checkedPageAPI(t *testing.T, p *dispatchProcess, id string) (int, string) {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/text", "", asReaderOfAsks(dispatchTestLogin))
	if answer.status != http.StatusOK {
		return answer.status, answer.code()
	}
	return answer.status, p.documentText(t, id)
}

func checkedPageRefusalLines(p *dispatchProcess, id string) []dispatchlog.Line {
	return append(p.linesMatching(logLine(checkedPageImmediateLog, "room", id)), p.linesMatching(logLine(checkedPageParkedLog, "room", id))...)
}

func requireNoCheckedPageRefusal(t *testing.T, id string, processes ...*dispatchProcess) {
	t.Helper()
	for _, p := range processes {
		p.awaitLinesQueuedSoFar(t)
		if lines := checkedPageRefusalLines(p, id); len(lines) > 0 {
			t.Fatalf("a process logged a refusal for document %s:\n%s", id, rawLines(lines))
		}
	}
}

func checkedPageOneLog(t *testing.T, id, message, cause string, processes ...*dispatchProcess) map[string]string {
	t.Helper()
	refusals := func() []dispatchlog.Line {
		var lines []dispatchlog.Line
		for _, p := range processes {
			lines = append(lines, p.linesMatching(logLine(message, "room", id))...)
		}
		return lines
	}
	testwait.Until(t, "a process to log the refusal", func() ([]dispatchlog.Line, bool) {
		lines := refusals()
		return lines, len(lines) > 0
	})
	for _, p := range processes {
		p.awaitLinesQueuedSoFar(t)
	}
	lines := refusals()
	if len(lines) != 1 {
		t.Fatalf("the processes logged the refusal %d times, want once:\n%s", len(lines), rawLines(lines))
	}
	line := lines[0]
	fields := map[string]string{}
	for name := range line.Attrs {
		fields[name], _ = line.Field(name)
	}
	if fields["room"] != id || fields["client"] != strconv.FormatUint(uint64(checkedPageInvalidClient), 10) || fields["error"] == "" || !strings.Contains(line.Raw, cause) {
		t.Fatalf("the refusal line names room %q, client %q and error %q, want room %s, the invalid part's client %d, an error and a cause naming %q: %s",
			fields["room"], fields["client"], fields["error"], id, checkedPageInvalidClient, cause, line.Raw)
	}
	t.Logf("the refusal line: %s", line.Raw)
	return fields
}
