//go:build multiprocess

// A page admitted below a content shape's read version cannot erase a block that holds the shape,
// on two real envoy-dispatch processes of this tree over one database and one NATS. The page, a
// statusPeer (acknowledged_edits_multiprocess_test.go) that presents the release before this one
// (staleFramePage), holds a frame that deletes a paragraph-only requirement while a page of this
// build adds a list into that requirement, which both processes create under
// DISPATCH_TEST_CREATE_STAGED=1. The commit that brings the list closes the stale page with 4412
// before any peer hears it, the stored read floor refuses its reconnect with 4425 on either
// process, also one whose room has not received the list, and nothing of its deletion applies,
// persists or relays. Each case asserts what it waits for, the stale socket's close or the room's
// answer, with an event that ends either way, and reports each assertion with t.Errorf and goes
// on, so a run without the boundary fails at the widened block's assertion, the data loss.

package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// staleFrameEnv is both processes' environment beside the test hooks: a registry heartbeat of ten
// minutes makes the live window, and with it the interval of the periodic recheck of admissions,
// thirty minutes, past the row's run, so only the content boundary can close the stale page; and
// each process creates the elements its manifest stages, the list in a requirement among them,
// which changes nothing a page is told.
var staleFrameEnv = map[string]string{
	"DISPATCH_TEST_PROCESS_HEARTBEAT": (10 * time.Minute).String(),
	"DISPATCH_TEST_CREATE_STAGED":     "1",
}

// staleFrameSeed is every case's document: a paragraph and a paragraph-only requirement, whose
// own words are staleFrameOwnWords.
const (
	staleFrameSeed     = "Before the requirement.\n\n:::requirement{#" + staleFrameBlock + "}\n" + staleFrameOwnWords + "\n:::\n"
	staleFrameBlock    = "kept"
	staleFrameOwnWords = "The requirement keeps its own words."
)

// staleFrameListWords are the items of the list the producer adds into the requirement.
var staleFrameListWords = []string{"first-late-word", "second-late-word"}

// The lines the processes write about a page below a document's read version: the commit's
// revocation of an admitted page, the refusal of a frame that reached the apply check, the
// refusal of an admission, and the periodic recheck's close, which no case may cause.
const (
	staleFrameRevokeLine  = "dispatch: close a document socket admitted below the document's read version; the provider reconnects"
	staleFrameRefuseLine  = "dispatch: refuse a document update from a page admitted below the document's read version"
	staleFrameBelowLine   = "dispatch: refuse a page below the document's read version"
	staleFrameRecheckLine = "dispatch: close a writable document socket the live server processes no longer admit; the provider reconnects"
)

// listSince is the read version of a list in a requirement: the since of requirement's
// content_versions entry block+ in this build's manifest.
func listSince(t *testing.T) int {
	t.Helper()
	entry, declared := pmdoc.Element{Kind: pmdoc.ContentElement, Block: "requirement", Name: string(pmdoc.BlockContentBlocks)}.ContentVersions()
	if !declared {
		t.Fatal("this build's manifest declares no content_versions entry block+ on requirement")
	}
	return entry.Since
}

// ───── the stack ─────────────────────────────────────────────────────────────

// staleFrameStack is two processes of this tree, A and B, on one database and NATS, each settling
// a document an hour after a change so no settlement writes a row a case compares; since is the
// read version of a list in a requirement, and page what a page of the release before this one
// presents: the version below since, and this build's schema_creatable, since this release makes
// no element creatable that the one before did not.
type staleFrameStack struct {
	pair  *dispatchPair
	since int
	page  schemaNumbers
}

func newStaleFrameStack(t *testing.T) *staleFrameStack {
	t.Helper()
	head := checkedPageHeadBinary(t)
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	start := func() *dispatchProcess {
		return startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: pair.nats, SigningKey: multiprocessSigningKey, Binary: head, SettleDelay: time.Hour, Env: staleFrameEnv,
		})
	}
	pair.a, pair.b = start(), start()
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)
	checkedPageLogBuild(t, "A", pair.a)
	since := listSince(t)
	s := &staleFrameStack{pair: pair, since: since, page: schemaNumbers{version: since - 1, creatable: pmdoc.SchemaCreatable()}}
	t.Logf("the stale page presents schema_version=%d schema_creatable=%d; this build reads %d", s.page.version, s.page.creatable, pmdoc.SchemaVersion())
	return s
}

// document creates an issue whose spec is staleFrameSeed through A, and answers its document's id.
func (s *staleFrameStack) document(t *testing.T) string {
	t.Helper()
	project := uniqueProjectKey(t, "STF")
	s.pair.a.createProject(t, project, "Stale frames")
	_, id := s.pair.a.createIssueIn(t, project, "A stale frame cannot erase a widened block", staleFrameSeed)
	return id
}

// ───── the stale page ────────────────────────────────────────────────────────

// dialAt dials the document on process as a page that presents page, sends its token, its
// SyncStep1 and then each of pending, as the editor's provider sends its pending edits again as a
// socket opens, and returns the socket once the room has answered the token and sent the document,
// or once the socket has ended: a refused page is closed before any document frame. A write that
// fails finds the socket ended, which its reader reports. It is statusPeer.connect at another
// schema, which never fails the test on the room's answer: the caller judges it.
func (p *statusPeer) dialAt(t *testing.T, process *dispatchProcess, page schemaNumbers, pending ...*keptEdit) *statusSocket {
	t.Helper()
	url := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?schema_version=%d&schema_creatable=%d", process.port, p.artifactID, page.version, page.creatable)
	header := asUser(p.login)
	conn := testwait.Until(t, fmt.Sprintf("the room at %s to take %s's socket", url, p.login), func() (dialAttempt, bool) {
		conn, response, err := gws.DefaultDialer.Dial(url, header)
		if err == nil {
			return dialAttempt{conn: conn}, true
		}
		refusal := err.Error()
		if response != nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			refusal = fmt.Sprintf("%s %q: %v", response.Status, strings.TrimSpace(string(body)), err)
		}
		return dialAttempt{refusal: refusal}, false
	}).conn
	socket := &statusSocket{conn: conn, changed: make(chan struct{}), stopped: make(chan struct{})}
	p.mu.Lock()
	p.socket = socket
	p.mu.Unlock()
	t.Cleanup(func() {
		_ = conn.Close()
		<-socket.stopped
	})
	token := p.frame(roomMessageAuth, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(roomAuthToken)
		encoder.WriteVarString(strconv.Itoa(page.version))
	}))
	_, _ = p.write(socket, token, nil)
	go p.read(socket)
	_, _ = p.write(socket, p.frame(roomMessageSync, ygsync.EncodeSyncStep1(p.doc)), nil)
	for _, edit := range pending {
		_, _ = p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(edit.update)), edit)
	}
	p.awaitSocket(t, socket, fmt.Sprintf("the room to answer %s's token at schema %d and send the document, or to close the socket", p.login, page.version), func() (string, bool) {
		scope, synced := admissionOf(socket)
		return fmt.Sprintf("%d frames sent and read", len(socket.trace)), (scope != "" && synced) || socket.ended
	})
	return socket
}

// admissionOf is the scope the room granted s's token, "" before any grant, and whether the room
// sent s a sync frame. The caller holds the peer's mu.
func admissionOf(s *statusSocket) (scope string, synced bool) {
	for _, message := range s.trace {
		switch {
		case message.sent:
		case message.frame.kind == roomMessageSync:
			synced = true
		case message.frame.kind == roomMessageAuth && scope == "":
			scope = message.frame.scope
		}
	}
	return scope, synced
}

// admission is admissionOf under the peer's lock.
func (p *statusPeer) admission(s *statusSocket) (scope string, synced bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return admissionOf(s)
}

// openStalePeer connects login's page at page to the document on process, and requires the room to
// admit it writable and answer its handshake with a 1: on a document that holds no content shape,
// the fleet of this build admits a page of the release before.
func openStalePeer(t *testing.T, process *dispatchProcess, login, artifactID string, page schemaNumbers) *statusPeer {
	t.Helper()
	peer := &statusPeer{login: login, artifactID: artifactID, doc: crdt.New()}
	socket := peer.dialAt(t, process, page)
	if scope, synced := peer.admission(socket); scope != "read-write" || !synced {
		t.Fatalf("the room admitted %s's page at %d/%d %q (sent the document: %t), want read-write on a document that holds no content shape: %v\n%s",
			login, page.version, page.creatable, scope, synced, peer.ending(socket), process.Output.String())
	}
	if state := peer.awaitHandshake(t); state != editAcknowledged {
		t.Fatalf("the room answered the handshake of %s's stale page %s, want acknowledged", login, state)
	}
	return peer
}

// holdDeletion deletes the requirement staleFrameBlock names from p's own document, as the page's
// editor applies an edit before it sends it, and keeps the update unsent: the frame the page
// holds. The requirement holds only its paragraph then, so the deletion is one any page could
// make, and a list a later edit puts inside the requirement goes with it wherever it applies.
func holdDeletion(t *testing.T, p *statusPeer) *keptEdit {
	t.Helper()
	if fault := requirementFault(p.doc, false); fault != "" {
		t.Fatalf("%s's page, before its deletion: %s", p.login, fault)
	}
	fragment := p.doc.GetXmlFragment("prosemirror")
	index := -1
	for i, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "requirement" {
			index = i
			break
		}
	}
	update := docspeer.Transact(p.doc, func(txn *crdt.Transaction) { fragment.Delete(txn, index, 1) })
	edit := &keptEdit{marker: "the deletion of requirement " + staleFrameBlock, update: update}
	p.mu.Lock()
	p.edits = append(p.edits, edit)
	p.mu.Unlock()
	t.Logf("%s's held deletion (%d bytes): %x", p.login, len(update), update)
	return edit
}

// releaseHeld writes edit on p's socket open now. A write that fails finds the socket ended, which
// its reader reports.
func (p *statusPeer) releaseHeld(edit *keptEdit) {
	_, _ = p.write(p.current(), p.frame(roomMessageSync, ygsync.EncodeUpdate(edit.update)), edit)
}

// settle sends the room a QueryAwareness on p's socket open now and waits until the room answers it
// or the socket ends, and answers whether it ended: barrier's wait, without its failure on an end,
// which a close row expects. A write that fails finds the socket ended.
func (p *statusPeer) settle(t *testing.T) (ended bool) {
	t.Helper()
	s := p.current()
	query, _ := p.write(s, p.frame(roomMessageQueryAwareness, nil), nil)
	answered := false
	p.awaitSocket(t, s, "the room's answer to "+p.login+"'s QueryAwareness, or the socket's end", func() (string, bool) {
		for _, message := range s.trace[query+1:] {
			if !message.sent && message.frame.kind == roomMessageAwareness {
				answered = true
			}
		}
		return fmt.Sprintf("%d frames after the query", len(s.trace)-query-1), answered || s.ended
	})
	return !answered
}

// closeOwn closes p's socket open now from the page's side, if it is still open, and returns once
// its reader has stopped.
func (p *statusPeer) closeOwn(t *testing.T) {
	t.Helper()
	s := p.current()
	_ = s.conn.Close()
	testwait.Receive(t, "the reader of "+p.login+"'s socket to stop", s.stopped)
}

// expectClosed reports, unless s ended on the room's close with code and reason, what s did.
func expectClosed(t *testing.T, p *statusPeer, s *statusSocket, code int, reason, what string) {
	t.Helper()
	p.mu.Lock()
	ended, readErr := s.ended, s.readErr
	p.mu.Unlock()
	var closed *gws.CloseError
	if !ended || !errors.As(readErr, &closed) || closed.Code != code || closed.Text != reason {
		t.Errorf("%s: the stale page's socket ended %t on %v, want the close %d %s", what, ended, readErr, code, reason)
		return
	}
	t.Logf("%s: the stale page's socket closed %d %s", what, closed.Code, closed.Text)
}

// ───── the document's state ──────────────────────────────────────────────────

// requirementFault is what doc lacks of the requirement staleFrameBlock names, "" when it holds it
// whole: its own paragraph, and, withList, after it a bullet list of every word of
// staleFrameListWords, in order.
func requirementFault(doc *crdt.Doc, withList bool) string {
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		return "the document does not read: " + err.Error()
	}
	children, text := []string{"paragraph"}, staleFrameOwnWords
	if withList {
		children, text = append(children, "bullet_list"), text+strings.Join(staleFrameListWords, "")
	}
	for _, block := range tree.Children {
		if block.Type != "requirement" || block.ID() != staleFrameBlock {
			continue
		}
		var held []string
		for _, child := range block.Children {
			held = append(held, child.Type)
		}
		if !slices.Equal(held, children) {
			return fmt.Sprintf("requirement %s holds %v, want %v", staleFrameBlock, held, children)
		}
		if got := nodeText(block); got != text {
			return fmt.Sprintf("requirement %s reads %q, want %q", staleFrameBlock, got, text)
		}
		return ""
	}
	return fmt.Sprintf("the document holds no requirement %s: %s", staleFrameBlock, doc.GetXmlFragment("prosemirror").ToXML())
}

// nodeText is the text of n and every node under it, in document order.
func nodeText(n *pmdoc.Node) string {
	text := n.Text
	for _, child := range n.Children {
		text += nodeText(child)
	}
	return text
}

// expectWidened reports what doc lacks of the widened requirement (requirementFault).
func expectWidened(t *testing.T, doc *crdt.Doc, where string) {
	t.Helper()
	if fault := requirementFault(doc, true); fault != "" {
		t.Errorf("%s: %s", where, fault)
	}
}

// expectWidenedText reports what markdown, a process's API read, lacks of the widened
// requirement: the block, its own words and each list item, in order.
func expectWidenedText(t *testing.T, markdown, where string) {
	t.Helper()
	at := 0
	for _, want := range append([]string{":::requirement{#" + staleFrameBlock, staleFrameOwnWords}, listItems()...) {
		found := strings.Index(markdown[at:], want)
		if found < 0 {
			t.Errorf("%s reads %q, which lacks %q after byte %d", where, markdown, want, at)
			return
		}
		at += found + len(want)
	}
}

// listItems is each word of staleFrameListWords as a bullet list's Markdown writes it.
func listItems() []string {
	items := make([]string, len(staleFrameListWords))
	for i, word := range staleFrameListWords {
		items[i] = "- " + word
	}
	return items
}

// expectSame reports how got differs from want (checkedPageDifference).
func expectSame(t *testing.T, got, want *crdt.Doc, where string) {
	t.Helper()
	if difference := checkedPageDifference(got, want); difference != "" {
		t.Errorf("%s differs from the document before the stale page's frame: %s", where, difference)
	}
}

// expectRowsUnchanged reports a change of the document's stored rows, count or bytes.
func expectRowsUnchanged(t *testing.T, before, after []checkedPageRow, when string) {
	t.Helper()
	if !slices.EqualFunc(before, after, func(a, b checkedPageRow) bool {
		return a.version == b.version && string(a.update) == string(b.update)
	}) {
		t.Errorf("the document's stored rows changed %s: %d rows before, %d after (both logged above)", when, len(before), len(after))
	}
}

// awaitCaughtUp waits until doc, a page's copy that the room's frames still reach, holds every
// clock and deletion want holds, or a client want lacks (checkedPageCaughtUp): a wait that ends
// either way, so the comparison after it judges.
func awaitCaughtUp(t *testing.T, doc, want *crdt.Doc, where string) {
	t.Helper()
	testwait.Until(t, where+" to hold the stored document", func() (string, bool) {
		return checkedPageCaughtUp(doc, want)
	})
}

// ───── the producer ──────────────────────────────────────────────────────────

// addList has p put a bullet list of staleFrameListWords into the requirement, after its paragraph,
// on p's own document, and send the room the update, as an editor that creates the shape sends it.
// It returns the edit, the producer's client and that client's clock after the list: a document
// holds the list once it holds that clock of that client.
func addList(t *testing.T, p *statusPeer) (*keptEdit, crdt.ClientID, uint64) {
	t.Helper()
	requirement := checkedPageElement(t, p.doc, "requirement")
	update := docspeer.Transact(p.doc, func(txn *crdt.Transaction) {
		list := crdt.NewYXmlElement("bullet_list")
		requirement.InsertElement(txn, requirement.Len(), list)
		for i, word := range staleFrameListWords {
			item := crdt.NewYXmlElement("list_item")
			list.InsertElement(txn, i, item)
			paragraph := crdt.NewYXmlElement("paragraph")
			item.InsertElement(txn, 0, paragraph)
			text := crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, text)
			text.Insert(txn, 0, word, nil)
		}
	})
	edit := sendCheckedPageUpdate(t, p, "the list in requirement "+staleFrameBlock, update, false)
	client := p.doc.ClientID()
	return edit, client, p.doc.StateVector().Clock(client)
}

// awaitHolds waits until p's document holds client's clock, the list addList made: the room p's
// socket is on has applied it and sent it.
func awaitHolds(t *testing.T, p *statusPeer, client crdt.ClientID, clock uint64) {
	t.Helper()
	s := p.current()
	p.awaitSocket(t, s, p.login+"'s page to hold the list", func() (string, bool) {
		return fmt.Sprintf("clock %d of %d", p.doc.StateVector().Clock(client), clock), p.doc.StateVector().Clock(client) >= clock || s.ended
	})
	if p.doc.StateVector().Clock(client) < clock {
		t.Fatalf("%s's socket ended before its page held the list: %v", p.login, p.ending(s))
	}
}

// ───── one case ──────────────────────────────────────────────────────────────

// staleFrameCase is one case's document on the stack, its stale page, and every other page it
// keeps open on either process.
type staleFrameCase struct {
	*staleFrameStack
	id     string
	stale  *statusPeer
	others []*statusPeer
}

// observe opens a page of this build on process, one of the case's others.
func (c *staleFrameCase) observe(t *testing.T, process *dispatchProcess, login string) *statusPeer {
	t.Helper()
	page := openStatusPeer(t, process, login, c.id)
	c.others = append(c.others, page)
	return page
}

// stored is the document's stored rows and its real stored load, logged under when.
func (c *staleFrameCase) stored(t *testing.T, when string) ([]checkedPageRow, *crdt.Doc) {
	t.Helper()
	return logCheckedPageRows(t, c.pair.database, c.id, when), checkedPageStored(t, c.pair.database, c.id)
}

// expectNothingLanded reports any effect of the stale page's deletion since before, the document's
// rows and stored load then: a stored row, a change of the stored load, or a page of the case that
// holds what before does not, once it holds what the store holds now.
func (c *staleFrameCase) expectNothingLanded(t *testing.T, rows []checkedPageRow, before *crdt.Doc, when string) {
	t.Helper()
	afterRows, after := c.stored(t, when)
	expectRowsUnchanged(t, rows, afterRows, when)
	expectSame(t, after, before, "the stored load "+when)
	for _, page := range c.others {
		page.barrier(t)
		awaitCaughtUp(t, page.doc, after, page.login+"'s page "+when)
		expectSame(t, page.doc, before, page.login+"'s page "+when)
	}
}

// expectWidenedEverywhere reports what a fresh page of each process, each process's API read and
// the document's stored load lack of the widened requirement.
func (c *staleFrameCase) expectWidenedEverywhere(t *testing.T, when string) {
	t.Helper()
	_, stored := c.stored(t, when)
	expectWidened(t, stored, "the stored load "+when)
	for _, process := range []*dispatchProcess{c.pair.a, c.pair.b} {
		name := c.pair.name(process)
		fresh := openStatusPeer(t, process, "erin", c.id)
		awaitCaughtUp(t, fresh.doc, stored, "a fresh page on "+name+" "+when)
		expectWidened(t, fresh.doc, "a fresh page on "+name+" "+when)
		expectWidenedText(t, process.documentText(t, c.id), name+"'s API read "+when)
	}
}

// expectNoRecheck reports a line of the periodic recheck's close for the document on either
// process: only the content boundary may close the stale page.
func (c *staleFrameCase) expectNoRecheck(t *testing.T) {
	t.Helper()
	for _, process := range []*dispatchProcess{c.pair.a, c.pair.b} {
		if lines := process.logLines(staleFrameRecheckLine, "room="+c.id); len(lines) > 0 {
			t.Errorf("%s logged the periodic recheck's close: %q", c.pair.name(process), lines)
		}
	}
}

// logGateLines records, in each process's order, every line the processes wrote about a page below
// the document's read version.
func (c *staleFrameCase) logGateLines(t *testing.T) {
	t.Helper()
	for _, process := range []*dispatchProcess{c.pair.a, c.pair.b} {
		for line := range strings.Lines(process.Output.String()) {
			if !strings.Contains(line, "room="+c.id) {
				continue
			}
			for _, message := range []string{staleFrameRevokeLine, staleFrameRefuseLine, staleFrameBelowLine} {
				if strings.Contains(line, message) {
					t.Logf("%s: %s", c.pair.name(process), strings.TrimSpace(line))
				}
			}
		}
	}
}

// reconnectRefused has the stale page reconnect to process at its own version with held in its
// sync, and reports unless the process closes it 4425 DOC_NEWER_CONTENT before any document frame.
// A reconnect the process admits writable is waited on until the room has answered held, so what
// it stored is in the store the assertions after it read. It answers the refusal's line, nil when
// the process wrote none.
func (c *staleFrameCase) reconnectRefused(t *testing.T, process *dispatchProcess, held *keptEdit) map[string]string {
	t.Helper()
	name := c.pair.name(process)
	c.stale.closeOwn(t)
	socket := c.stale.dialAt(t, process, c.page, held)
	if scope, synced := c.stale.admission(socket); scope != "" || synced {
		state := editState("unanswered")
		if scope == "read-write" {
			state = c.stale.answer(t, held)
		}
		t.Errorf("%s admitted the stale page's reconnect at %d %q (sent the document: %t) and answered its deletion %s; want the close %d %s before any document frame",
			name, c.page.version, scope, synced, state, contracts.DocumentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason)
		return nil
	}
	expectClosed(t, c.stale, socket, contracts.DocumentNewerContentCloseCode, contracts.DocumentNewerContentCloseReason, "the reconnect to "+name)
	// The process writes the line before its close, but the test reads its output through a pipe,
	// so the close can reach the page first.
	process.waitForLog(t, 30*time.Second, staleFrameBelowLine, "room="+c.id)
	lines := process.logLines(staleFrameBelowLine, "room="+c.id)
	fields := logAttributes(lines[len(lines)-1])
	t.Logf("%s's refusal: %s", name, strings.TrimSpace(lines[len(lines)-1]))
	if fields["schema_version"] != strconv.Itoa(c.page.version) {
		t.Errorf("%s's refusal names schema_version %q, want the stale page's %d", name, fields["schema_version"], c.page.version)
	}
	return fields
}

// ───── the row ───────────────────────────────────────────────────────────────

// A page admitted writable below the read version of a list in a requirement cannot erase a
// requirement that holds one, on either process, each case on a document of its own that holds no
// shape at its start. Cases local and relayed: the stale page holds a frame that deletes the
// paragraph-only requirement; a page of this build on the stale page's process, or on the other,
// adds a list into it; once the stale page's process holds the list, the frame goes. Its socket
// closes 4412 DOC_ADMISSION_REVOKED and never receives the list, the frame lands nowhere, the
// block stands everywhere, and the same page reconnecting to each process with the deletion in its
// sync is closed 4425 DOC_NEWER_CONTENT before any document frame. Case reconnect: the stale page
// closes its own socket before the list arrives, so no revocation is waited on, and its reconnect
// to each process is closed 4425 the same way. Case lagging room, resident and loaded: A's appends
// are held, so B, which hears another process's durable change only through the store, has no list
// when the stale page, closed 4412 by A's commit, reconnects to B: the floor A stored before its
// commit makes B close it 4425 though B's own room stands below the read version; once A's hold
// is released the block, its list and its words stand on both processes and in the store.
func TestAStaleFrameCannotEraseAWidenedBlockOnEitherProcess(t *testing.T) {
	t.Parallel()
	s := newStaleFrameStack(t)
	t.Run("local", func(t *testing.T) { checkHeldFrame(t, s, false) })
	t.Run("relayed", func(t *testing.T) { checkHeldFrame(t, s, true) })
	t.Run("reconnect", func(t *testing.T) { checkReconnect(t, s) })
	t.Run("lagging-room-resident", func(t *testing.T) { checkLaggingRoom(t, s, true) })
	t.Run("lagging-room-loaded", func(t *testing.T) { checkLaggingRoom(t, s, false) })
}

// checkHeldFrame runs case local, with the producer on the stale page's process A, or case
// relayed, with the producer on B and a third page on A that holds the list before the frame goes.
func checkHeldFrame(t *testing.T, s *staleFrameStack, relayed bool) {
	t.Helper()
	c := &staleFrameCase{staleFrameStack: s, id: s.document(t)}
	a, b := s.pair.a, s.pair.b
	c.stale = openStalePeer(t, a, dispatchTestLogin, c.id, s.page)
	onA := c.observe(t, a, "bob")
	producerOn := a
	if relayed {
		producerOn = b
	}
	c.observe(t, b, "carol")
	producer := c.observe(t, producerOn, "dave")
	held := holdDeletion(t, c.stale)

	list, client, clock := addList(t, producer)
	if state := producer.answer(t, list); state != editAcknowledged {
		t.Fatalf("the room answered the producer's list %s, want acknowledged: a process of this build creates it under DISPATCH_TEST_CREATE_STAGED=1", state)
	}
	awaitHolds(t, onA, client, clock)
	rows, before := c.stored(t, "before the stale page's frame")
	expectWidened(t, before, "the stored load before the stale page's frame")

	c.stale.releaseHeld(held)
	state := c.stale.answer(t, held)
	t.Logf("the stale page's frame: %s", state)
	expectClosed(t, c.stale, c.stale.current(), contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason, "the held frame")
	if got := c.stale.doc.StateVector().Clock(client); got != 0 {
		t.Errorf("the stale page received the list: its document holds clock %d of the producer's client", got)
	}
	c.expectNothingLanded(t, rows, before, "after the stale page's frame")
	c.expectWidenedEverywhere(t, "after the stale page's frame")
	c.expectNoRecheck(t)

	for _, process := range []*dispatchProcess{a, b} {
		c.reconnectRefused(t, process, held)
	}
	c.expectNothingLanded(t, rows, before, "after the stale page's reconnects")
	c.expectWidenedEverywhere(t, "after the stale page's reconnects")
	c.expectNoRecheck(t)
	c.logGateLines(t)
}

// checkReconnect runs case reconnect: a page on each process keeps its room resident throughout,
// the stale page on A sees the paragraph-only requirement, makes its deletion and closes its own
// socket, the producer on A then adds the list, and once both rooms hold it the stale page
// reconnects to each process with the deletion in its sync.
func checkReconnect(t *testing.T, s *staleFrameStack) {
	t.Helper()
	c := &staleFrameCase{staleFrameStack: s, id: s.document(t)}
	a, b := s.pair.a, s.pair.b
	keepA, keepB := c.observe(t, a, "bob"), c.observe(t, b, "carol")
	c.stale = openStalePeer(t, a, dispatchTestLogin, c.id, s.page)
	held := holdDeletion(t, c.stale)
	c.stale.closeOwn(t)

	producer := c.observe(t, a, "dave")
	list, client, clock := addList(t, producer)
	if state := producer.answer(t, list); state != editAcknowledged {
		t.Fatalf("the room answered the producer's list %s, want acknowledged", state)
	}
	awaitHolds(t, keepA, client, clock)
	awaitHolds(t, keepB, client, clock)
	rows, before := c.stored(t, "before the stale page's reconnects")
	expectWidened(t, before, "the stored load before the stale page's reconnects")

	for _, process := range []*dispatchProcess{a, b} {
		c.reconnectRefused(t, process, held)
	}
	c.expectNothingLanded(t, rows, before, "after the stale page's reconnects")
	c.expectWidenedEverywhere(t, "after the stale page's reconnects")
	c.expectNoRecheck(t)
	c.logGateLines(t)
}

// checkLaggingRoom runs case lagging room: with B's room of the document resident, a page on B
// keeping it open from the start, or with B holding no room of it until the reconnect.
func checkLaggingRoom(t *testing.T, s *staleFrameStack, resident bool) {
	t.Helper()
	c := &staleFrameCase{staleFrameStack: s, id: s.document(t)}
	a, b := s.pair.a, s.pair.b
	if resident {
		c.observe(t, b, "carol")
	}
	c.stale = openStalePeer(t, a, dispatchTestLogin, c.id, s.page)
	onA := c.observe(t, a, "bob")
	producer := c.observe(t, a, "dave")
	held := holdDeletion(t, c.stale)
	rows, _ := c.stored(t, "before the list")

	// No passing run reaches the bound: the release below ends the hold.
	a.holdPersistence(t, c.id, 10*time.Minute)
	list, client, clock := addList(t, producer)
	awaitHolds(t, onA, client, clock)
	if !c.stale.settle(t) {
		t.Errorf("the stale page's socket on A stayed open after A's room applied the list")
	}
	expectClosed(t, c.stale, c.stale.current(), contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason, "A's commit of the list")
	if got := c.stale.doc.StateVector().Clock(client); got != 0 {
		t.Errorf("the stale page received the list: its document holds clock %d of the producer's client", got)
	}

	if text := b.documentText(t, c.id); strings.Contains(text, staleFrameListWords[0]) {
		t.Fatalf("B reads the list before A's hold is released, so its room does not lag and the case proves nothing: %q", text)
	}
	if rooms := b.residentRooms(t); slices.Contains(rooms, c.id) != resident {
		t.Fatalf("B's resident rooms %v, want the document's resident %t", rooms, resident)
	}
	fields := c.reconnectRefused(t, b, held)
	if fields != nil {
		if content, err := strconv.Atoi(fields["content_since"]); err != nil || content >= s.since {
			t.Errorf("B's refusal names content_since %q, want B's own room's content below the list's read version %d", fields["content_since"], s.since)
		}
		if fields["read_floor"] != strconv.Itoa(s.since) {
			t.Errorf("B's refusal names read_floor %q, want %d, which A stored before its commit", fields["read_floor"], s.since)
		}
	}
	rowsHeld, _ := c.stored(t, "after the reconnect to B, A's append still held")
	expectRowsUnchanged(t, rows, rowsHeld, "while A's append is held")
	for _, page := range c.others {
		if page != onA && page != producer {
			page.barrier(t)
			if fault := requirementFault(page.doc, false); fault != "" {
				t.Errorf("%s's page on B after the refused reconnect: %s", page.login, fault)
			}
		}
	}

	a.releasePersistence(t, c.id)
	if state := producer.answer(t, list); state != editAcknowledged {
		t.Errorf("the room answered the producer's list %s once A's hold was released, want acknowledged", state)
	}
	c.expectWidenedEverywhere(t, "after A's hold was released")
	c.expectNoRecheck(t)
	// The order is what the assertions above prove, so a case where one failed logs none of it.
	if !t.Failed() {
		t.Log("order: A's room applied the list and sent it to bob's page on A; its append was held")
		t.Log("order: B refused the stale page's reconnect while A's append of the list was held")
		t.Log("order: A stored the list once its hold was released")
	}
	c.logGateLines(t)
}
