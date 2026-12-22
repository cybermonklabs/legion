//go:build multiprocess

// A page's update that puts into a document what the Proof schema never admits has no effect, on
// two real envoy-dispatch processes of this tree over one database and one NATS: refused at its
// own apply with the refusal message, SyncStatus 0 and the 4413 close, or, for a part that parks
// on a predecessor the room lacks, answered 0 and refused when the predecessor arrives, whichever
// page, process or restart supplies it, with no page closed. Every case reads the room on each
// process through a page opened after it, the real stored load, the stored rows, the frames of the
// other pages and the API. Ordinary edits that break a count rule when they merge, and attributes
// the read carries, apply without refusal. The comparisons against an earlier build live in
// twobuild_page_update_check_test.go. Each page is a statusPeer
// (acknowledged_edits_multiprocess_test.go), which reads SyncStatus, stateless and close frames.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── the stack ─────────────────────────────────────────────────────────────

// checkedPageStack is a pair of this tree's processes on one database and NATS, each settling a
// document an hour after a change so no settlement writes a row a case compares.
type checkedPageStack struct {
	pair *dispatchPair
	head string
}

// newCheckedPageStack reserves two process slots, opens an isolated database and NATS, and starts
// two processes of this tree.
func newCheckedPageStack(t *testing.T) *checkedPageStack {
	t.Helper()
	head := checkedPageHeadBinary(t)
	dispatchSlots.reserve(t, 2)
	s := &checkedPageStack{pair: newPair(t), head: head}
	s.startHeads(t)
	checkedPageLogBuild(t, "A", s.pair.a)
	return s
}

var checkedPageCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// checkedPageHeadBinary is this tree's envoy-dispatch, stamped with DISPATCH_TEST_SOURCE_COMMIT
// when that variable is set and unstamped otherwise, as cmdtest.Build builds every other row's
// binary. The build is logged either way so a run's output names what it ran.
func checkedPageHeadBinary(t *testing.T) string {
	t.Helper()
	commit := os.Getenv("DISPATCH_TEST_SOURCE_COMMIT")
	if commit == "" {
		t.Log("source build: unstamped (DISPATCH_TEST_SOURCE_COMMIT unset)")
		return cmdtest.Build(t, "envoy-dispatch", serverTag)
	}
	if !checkedPageCommitPattern.MatchString(commit) {
		t.Fatalf("DISPATCH_TEST_SOURCE_COMMIT=%q: set it to a whole commit ID or leave it unset", commit)
	}
	t.Logf("source build: stamped commit %s", commit)
	return cmdtest.BuildStamped(t, "envoy-dispatch", commit, serverTag)
}

// start starts one process of this tree and returns once it answers /healthz.
func (s *checkedPageStack) start(t *testing.T) *dispatchProcess {
	t.Helper()
	p := startDispatchProcessWith(t, s.pair.databaseURL(t), dispatchOptions{
		NATSURL: s.pair.nats, SigningKey: multiprocessSigningKey, Binary: s.head, SettleDelay: time.Hour,
	})
	p.waitHealthy(t)
	return p
}

// startHeads starts A and B of this tree.
func (s *checkedPageStack) startHeads(t *testing.T) {
	t.Helper()
	s.pair.a = s.start(t)
	s.pair.b = s.start(t)
}

// restartHeads stops A and B at once, each as a deploy stops it, and starts both again: every room
// loads from the store.
func (s *checkedPageStack) restartHeads(t *testing.T) {
	t.Helper()
	stop(t, s.pair.a, s.pair.b)
	s.startHeads(t)
}

// document creates an issue whose spec is seed through A, and answers its document's id and the
// text the API reads of it.
func (s *checkedPageStack) document(t *testing.T, seed string) (string, string) {
	t.Helper()
	project := uniqueProjectKey(t, "CHK")
	s.pair.a.createProject(t, project, "Page update checks")
	_, id := s.pair.a.createIssueIn(t, project, "What a page's update may insert", seed)
	return id, s.pair.a.documentText(t, id)
}

// requireRooms opens a page on each process and requires the room's document it is sent to be
// want, once that room has caught up, the page still open after it; then requires the real stored
// load to be want.
func (s *checkedPageStack) requireRooms(t *testing.T, id string, want *crdt.Doc, when string) {
	t.Helper()
	for _, p := range []*dispatchProcess{s.pair.a, s.pair.b} {
		page := openStatusPeer(t, p, "dave", id)
		awaitCheckedPageDoc(t, page.doc, want, fmt.Sprintf("the room on %s %s", s.pair.name(p), when))
		requireCheckedPageOpen(t, page, "a page opened "+when)
	}
	requireCheckedPageSame(t, checkedPageStored(t, s.pair.database, id), want, "the real stored load "+when)
}

// apiText is the text both processes' API reads of the document, which must agree.
func (s *checkedPageStack) apiText(t *testing.T, id string) string {
	t.Helper()
	a, b := s.pair.a.documentText(t, id), s.pair.b.documentText(t, id)
	if a != b {
		t.Fatalf("A reads the document as %q and B as %q", a, b)
	}
	return a
}

// ───── a page's frames ───────────────────────────────────────────────────────

// sendCheckedPageUpdate sends update in one Update frame of p's socket as the edit name, logging
// its bytes. local applies it to p's own document first, as an editor applies its edit before it
// sends it; a page that makes a hand-made edit the schema never admits sends it without holding it.
func sendCheckedPageUpdate(t *testing.T, p *statusPeer, name string, update []byte, local bool) *keptEdit {
	t.Helper()
	t.Logf("%s's update %s (%d bytes): %x", p.login, name, len(update), update)
	if local {
		checkedPageApply(t, p.doc, update)
	}
	edit := &keptEdit{marker: name, update: update}
	p.mu.Lock()
	p.edits = append(p.edits, edit)
	socket := p.socket
	p.mu.Unlock()
	if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(update)), edit); err != nil {
		t.Fatalf("send %s's update %s: %v", p.login, name, err)
	}
	return edit
}

// checkedPageRefusals is every refusal message (contracts.DocumentUpdateRefusedMessagePrefix) s
// read, in order, with the place of each in s's trace. The caller holds the peer's mu.
func checkedPageRefusals(s *statusSocket) (payloads []string, at []int) {
	for index, message := range s.trace {
		if !message.sent && message.frame.kind == roomMessageStateless && strings.HasPrefix(message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix) {
			payloads = append(payloads, strings.TrimPrefix(message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix))
			at = append(at, index)
		}
	}
	return payloads, at
}

// requireCheckedPageOpen fails the test unless p's socket is open once the room has answered a
// barrier sent after every frame before it, and p has read no refusal message.
func requireCheckedPageOpen(t *testing.T, p *statusPeer, who string) {
	t.Helper()
	p.barrier(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.socket.ended {
		t.Fatalf("%s's socket ended: %v", who, p.socket.readErr)
	}
	if payloads, _ := checkedPageRefusals(p.socket); len(payloads) > 0 {
		t.Fatalf("%s read a refusal message: %q", who, payloads)
	}
}

// checkedPageUpdatesRead is how many Update frames p's open socket read from the room.
func checkedPageUpdatesRead(p *statusPeer) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, message := range p.socket.trace {
		if !message.sent && message.frame.kind == roomMessageSync && message.frame.syncKind == ygsync.MsgUpdate {
			count++
		}
	}
	return count
}

// checkedPageTraceLength is how many frames p's open socket has sent and read.
func checkedPageTraceLength(p *statusPeer) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.socket.trace)
}

// checkedPageSyncStep1sRead is how many SyncStep1 frames p's open socket read from the room past
// its first from frames: the room's asks for p's state (Server.ResyncPeer) after them.
func checkedPageSyncStep1sRead(p *statusPeer, from int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, message := range p.socket.trace[from:] {
		if !message.sent && message.frame.kind == roomMessageSync && message.frame.syncKind == ygsync.MsgSyncStep1 {
			count++
		}
	}
	return count
}

// requireCheckedPageRefusal requires the room's refusal of edit, which p sent: the refusal
// message naming client and clock alone, then SyncStatus 0, then the close with code 4413 and
// reason DOC_UPDATE_REFUSED. A build that applies the update answers it 1 instead, which fails here
// as the invalid content applied.
func requireCheckedPageRefusal(t *testing.T, p *statusPeer, edit *keptEdit, client crdt.ClientID, clock uint64) {
	t.Helper()
	if state := p.answer(t, edit); state != editNotStored {
		t.Fatalf("the room answered the update %s, which inserts what the schema never admits, %s; want SyncStatus 0 and the refusal: it applied the update", edit.marker, state)
	}
	p.awaitEnd(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.socket
	var closed *gws.CloseError
	if !errors.As(s.readErr, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
		t.Fatalf("the refused page's socket ended with %v, want the close %d %s", s.readErr, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
	}
	payloads, at := checkedPageRefusals(s)
	status := -1
	for index, message := range s.trace {
		if !message.sent && message.frame.kind == roomMessageSyncStatus && !message.frame.applied {
			status = index
		}
	}
	if len(payloads) != 1 || status < at[0] {
		t.Fatalf("the page read refusal messages %q at %v and its SyncStatus 0 at %d, want one message before the status", payloads, at, status)
	}
	var pairs [][2]uint64
	if err := json.Unmarshal([]byte(payloads[0]), &pairs); err != nil {
		t.Fatalf("read the refusal message %q: %v", payloads[0], err)
	}
	if len(pairs) != 1 || pairs[0] != [2]uint64{uint64(client), clock} {
		t.Fatalf("the refusal message names %v, want client %d's smallest refused clock %d alone", pairs, client, clock)
	}
	t.Logf("refusal of %s: message %s at frame %d, SyncStatus 0 at frame %d, close %d %s", edit.marker, payloads[0], at[0], status, closed.Code, closed.Text)
}

// requireCheckedPageRowsUnchanged fails unless after holds the rows before held, count and bytes.
func requireCheckedPageRowsUnchanged(t *testing.T, before, after []checkedPageRow) {
	t.Helper()
	if !slices.EqualFunc(before, after, func(a, b checkedPageRow) bool {
		return a.version == b.version && string(a.update) == string(b.update)
	}) {
		t.Fatalf("the document's stored rows changed: %d rows before, %d after (both logged above)", len(before), len(after))
	}
}

// requireCheckedPageLogCount requires the processes to hold n lines of message for the document.
func requireCheckedPageLogCount(t *testing.T, s *checkedPageStack, id, message string, n int) {
	t.Helper()
	if lines := append(s.pair.a.logLines(message, "room="+id), s.pair.b.logLines(message, "room="+id)...); len(lines) != n {
		t.Fatalf("the processes logged %d refusal lines, want %d: %q", len(lines), n, lines)
	}
}

// ───── the hand-made updates ─────────────────────────────────────────────────

// checkedPageAttribute sets the first paragraph's attribute key to value, which ygo stores as it is.
func checkedPageAttribute(t *testing.T, doc *crdt.Doc, key string, value any) []byte {
	t.Helper()
	paragraph := checkedPageElement(t, doc, "paragraph")
	return docspeer.Transact(doc, func(txn *crdt.Transaction) { paragraph.SetAttributeValue(txn, key, value) })
}

// checkedPageMark formats the whole of the document's first text with the mark name, its payload
// value.
func checkedPageMark(t *testing.T, doc *crdt.Doc, name string, value any) []byte {
	t.Helper()
	text := crafted.FirstText(doc.GetXmlFragment("prosemirror"))
	if text == nil {
		t.Fatal("the document holds no text to mark")
	}
	return docspeer.Transact(doc, func(txn *crdt.Transaction) {
		text.Format(txn, 0, text.Len(), crdt.Attributes{name: value})
	})
}

// checkedPageNestedLink is crafted.NestedLinkUpdate: a link mark whose attribute nests nested.
func checkedPageNestedLink(t *testing.T, doc *crdt.Doc, nested any) []byte {
	t.Helper()
	update, err := crafted.NestedLinkUpdate(doc, nested)
	if err != nil {
		t.Fatal(err)
	}
	return update
}

// checkedPageDeepChain writes, at the document's top level, a chain whose text stands level
// levels down (crafted.WriteDeepChain).
func checkedPageDeepChain(doc *crdt.Doc, level int) []byte {
	fragment := doc.GetXmlFragment("prosemirror")
	return docspeer.Transact(doc, func(txn *crdt.Transaction) { crafted.WriteDeepChain(txn, fragment, level, "deep") })
}

// ───── updates outside the schema ────────────────────────────────────────────

// checkedPageRefusalRow is one hand-made update judged at its own apply: refused there, answered
// SyncStatus 0 with no close, as every update ygo's decoder fails on is answered (decoder), or one
// of the bounds the read accepts, which applies (accepted).
type checkedPageRefusalRow struct {
	name   string
	change func(*testing.T, *crdt.Doc) []byte
	// cause is a part of the refusal line, and clock the smallest refused clock.
	cause             string
	clock             uint64
	decoder, accepted bool
}

// checkedPageDepthClock is the smallest clock the refusal of a chain whose text stands
// pmdoc.MaxTreeDepth+1 levels down names: WriteDeepChain writes MaxTreeDepth-1 blockquotes and a
// paragraph from clock 0, each one clock, so the text, the first node past the bound, is clock
// MaxTreeDepth.
const checkedPageDepthClock = pmdoc.MaxTreeDepth

func checkedPageRefusalRows() []checkedPageRefusalRow {
	return []checkedPageRefusalRow{
		{name: "1-list-in-a-requirement", cause: "bullet_list",
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageChild(t, doc, "requirement", "bullet_list")
			}},
		{name: "2-heading-in-a-check", cause: "heading",
			change: func(t *testing.T, doc *crdt.Doc) []byte { return checkedPageChild(t, doc, "check", "heading") }},
		{name: "4-strong-mark-payload-true", cause: "strong",
			change: func(t *testing.T, doc *crdt.Doc) []byte { return checkedPageMark(t, doc, "strong", true) }},
		{name: "undeclared-attribute-on-a-requirement", cause: "stray",
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				requirement := checkedPageElement(t, doc, "requirement")
				return docspeer.Transact(doc, func(txn *crdt.Transaction) { requirement.SetAttributeValue(txn, "stray", true) })
			}},
		{name: "6-node-attribute-101-arrays-around-a-scalar", decoder: true,
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageAttribute(t, doc, "nested", crafted.NestedValue(101))
			}},
		{name: "7-node-attribute-101-arrays-empty-innermost", cause: "nests",
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageAttribute(t, doc, "nested", crafted.NestedEmptyArrays(101))
			}},
		{name: "8-mark-attribute-nested-100", cause: "nests",
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageNestedLink(t, doc, crafted.NestedValue(100))
			}},
		{name: "9-node-1001-levels-deep", cause: strconv.Itoa(pmdoc.MaxTreeDepth+1) + " levels deep", clock: checkedPageDepthClock,
			change: func(t *testing.T, doc *crdt.Doc) []byte { return checkedPageDeepChain(doc, pmdoc.MaxTreeDepth+1) }},
		{name: "bound-node-attribute-100-arrays", accepted: true,
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageAttribute(t, doc, "nested", crafted.NestedValue(100))
			}},
		{name: "bound-mark-attribute-nested-99", accepted: true,
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageNestedLink(t, doc, crafted.NestedValue(99))
			}},
		{name: "bound-node-1000-levels-deep", accepted: true,
			change: func(t *testing.T, doc *crdt.Doc) []byte { return checkedPageDeepChain(doc, pmdoc.MaxTreeDepth) }},
	}
}

// A page's update outside the schema, on two real processes: the sender, a page on A; a second
// page on A and one on B. A list in a requirement, a heading in a check, a strong mark whose
// payload is true, an attribute a requirement does not declare set on a live requirement, and an
// update past one of the read's bounds (a node attribute of 101 arrays whose innermost is empty,
// a mark attribute nested 100 deep, a node 1,001 levels deep) are refused with the message,
// SyncStatus 0, the close and one line naming the room, the connection and the cause, and change
// nothing on either process, in the store or on the other pages. A node attribute of 101 arrays
// around a scalar, which ygo's decoder fails on, is answered as every such update is: SyncStatus
// 0, no refusal message, no close, no refusal log, socket still writable. An update at each of
// the read's bounds applies and is stored. A list in a requirement that parks on a predecessor
// the room lacks, alone or beside a valid edit in one frame, is answered 0 and refused when the
// predecessor lands (checkParkedPage).
func TestAPageUpdateOutsideTheSchemaHasNoEffectOnEitherProcess(t *testing.T) {
	t.Parallel()
	// Each subtest runs on a stack of its own, whose processes it starts and stops.
	t.Run("own-apply", func(t *testing.T) { checkOwnApplies(t) })
	for _, mode := range []checkedPageParkMode{parkThenRestart, predecessorFromB, predecessorFromTheSender, mixedSenderOpen, mixedSenderGone, mixedRestartBeforeP} {
		t.Run(string(mode), func(t *testing.T) { checkParkedPage(t, newCheckedPageStack(t), mode) })
	}
}

// checkOwnApplies runs the cases refused, or answered, at the update's own apply, each on a
// document of its own.
func checkOwnApplies(t *testing.T) {
	t.Helper()
	s := newCheckedPageStack(t)
	for _, row := range checkedPageRefusalRows() {
		t.Run(row.name, func(t *testing.T) {
			id, earlier := s.document(t, checkedPageSeed)
			sender := openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
			others := []*statusPeer{openStatusPeer(t, s.pair.a, "bob", id), openStatusPeer(t, s.pair.b, "carol", id)}
			state := crdt.EncodeStateAsUpdateV1(sender.doc, nil)
			before := checkedPageCopy(t, state, checkedPageControlClient)
			rows := logCheckedPageRows(t, s.pair.database, id, "before the update")
			reads := []int{checkedPageUpdatesRead(others[0]), checkedPageUpdatesRead(others[1])}
			update := row.change(t, checkedPageCopy(t, state, checkedPageInvalidClient))
			// What the update leaves where nothing checks it: the control the row's refusal is
			// measured against, which must change the document, or the row proves nothing.
			applied := checkedPageCopy(t, state, checkedPageControlClient)
			err := crdt.ApplyUpdateV1(applied, update, nil)
			switch {
			case row.decoder && err == nil:
				t.Fatal("ygo's decoder takes the update the decoder row sends")
			case !row.decoder && err != nil:
				t.Fatalf("ygo's decoder refuses the update: %v", err)
			case !row.decoder && checkedPageDifference(applied, before) == "":
				t.Fatal("the update changes nothing where nothing checks it")
			}

			if row.accepted {
				edit := sendCheckedPageUpdate(t, sender, row.name, update, true)
				if state := sender.answer(t, edit); state != editAcknowledged {
					t.Fatalf("the room answered the update at the read's bound %s, want acknowledged", state)
				}
				requireCheckedPageOpen(t, sender, "the sender")
				s.requireRooms(t, id, applied, "after the update at the bound")
				if stored := logCheckedPageRows(t, s.pair.database, id, "after the update"); len(stored) == len(rows) {
					t.Fatal("the update at the read's bound was not stored")
				}
				requireNoCheckedPageRefusal(t, id, s.pair.a, s.pair.b)
				statusA, textA := checkedPageAPI(t, s.pair.a, id)
				statusB, textB := checkedPageAPI(t, s.pair.b, id)
				t.Logf("the API answers %d on A and %d on B", statusA, statusB)
				if statusA != statusB || textA != textB {
					t.Fatalf("A answers %d %q and B %d %q", statusA, textA, statusB, textB)
				}
				return
			}
			// Every other update has no effect. The room refuses it with the message, SyncStatus 0
			// and the close, or answers the decoder row's as it answers every update ygo's decoder
			// fails on: SyncStatus 0, no refusal message, no close and no refusal log.
			edit := sendCheckedPageUpdate(t, sender, row.name, update, false)
			when := "after the refusal"
			if row.decoder {
				when = "after the update the decoder fails on"
				if state := sender.answer(t, edit); state != editNotStored {
					t.Fatalf("the room answered an update its decoder fails on %s, want SyncStatus 0, its answer to every such update", state)
				}
			} else {
				requireCheckedPageRefusal(t, sender, edit, checkedPageInvalidClient, row.clock)
			}
			s.requireRooms(t, id, before, when)
			requireCheckedPageRowsUnchanged(t, rows, logCheckedPageRows(t, s.pair.database, id, when))
			for i, other := range others {
				requireCheckedPageOpen(t, other, other.login)
				if read := checkedPageUpdatesRead(other); read != reads[i] {
					t.Fatalf("%s read %d Update frames %s, %d before it", other.login, read, when, reads[i])
				}
				requireCheckedPageSame(t, other.doc, before, other.login+"'s document")
			}
			if text := s.apiText(t, id); text != earlier {
				t.Fatalf("the API reads %q %s, want the earlier %q", text, when, earlier)
			}
			if row.decoder {
				// The sender's socket stays writable for the next edit.
				requireCheckedPageOpen(t, sender, "the sender after the decoder failure")
				after := sender.send(t, "After the decoder failure.")
				if state := sender.answer(t, after); state != editAcknowledged {
					t.Fatalf("the room answered the edit after the decoder failure %s, want acknowledged", state)
				}
				requireCheckedPageOpen(t, sender, "the sender after the follow-up edit")
				requireNoCheckedPageRefusal(t, id, s.pair.a, s.pair.b)
				return
			}
			fields := checkedPageOneLog(t, id, checkedPageImmediateLog, row.cause, s.pair.a, s.pair.b)
			if fields["connection"] == "" || fields["connection"] == "0" {
				t.Fatalf("the refusal line names no connection: %v", fields)
			}
			if lines := s.pair.a.logLines(checkedPageImmediateLog, "room="+id); len(lines) != 1 {
				t.Fatalf("A, which holds the sender's socket, logged %d refusal lines, want the one", len(lines))
			}
		})
	}
}

// checkedPageParkMode is one way a list in a requirement that parks on its predecessor P meets P:
// the list alone, whose P arrives after a restart of both processes, from a page on B or from the
// page that sent the list; or the mixed frame, the list beside a valid edit, with its sender
// connected, gone before P, or with a restart of both processes between the park and P.
type checkedPageParkMode string

const (
	parkThenRestart          checkedPageParkMode = "3a-restart-before-the-predecessor"
	predecessorFromB         checkedPageParkMode = "3b-predecessor-from-the-other-process"
	predecessorFromTheSender checkedPageParkMode = "3c-predecessor-from-the-same-page"
	mixedSenderOpen          checkedPageParkMode = "5-mixed-frame"
	mixedSenderGone          checkedPageParkMode = "5-mixed-frame-sender-disconnected-before-the-predecessor"
	mixedRestartBeforeP      checkedPageParkMode = "5-mixed-frame-restart-between-the-park-and-the-predecessor"
)

func (m checkedPageParkMode) mixed() bool { return strings.HasPrefix(string(m), "5-") }

func (m checkedPageParkMode) restartsBeforeP() bool {
	return m == parkThenRestart || m == mixedRestartBeforeP
}

// checkParkedPage runs one parked case: the sender on A sends the list, or the mixed frame, which
// parks on P. The update is answered 0, since its parked part waits unjudged (ygo's
// AnswerParkedNotApplied, docs/parked_resync.go), closes nothing and is stored, and the rooms, the
// stored load and the API hold only its valid part. P then arrives from a page that stays open, the
// list is refused when it would land: no room, page or stored load holds it, no stored row holds a
// struct of its client, one line names the room, its client and the cause, and the page that sent P
// keeps writing. A sender still on the socket the room answered 0 is asked for its state again once
// the landing refused the part (refusedSuffix): it reads the room's SyncStep1, and its SyncStep2,
// which lacks the refused struct, closes nothing. After a restart of both processes every read is
// the same.
func checkParkedPage(t *testing.T, s *checkedPageStack, mode checkedPageParkMode) {
	t.Helper()
	id, _ := s.document(t, checkedPageSeed)
	sender := openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
	onA := openStatusPeer(t, s.pair.a, "bob", id)
	onB := openStatusPeer(t, s.pair.b, "carol", id)
	state := crdt.EncodeStateAsUpdateV1(sender.doc, nil)
	rows := logCheckedPageRows(t, s.pair.database, id, "before the update")
	parking := checkedPageParked(t, state)
	update := parking.invalid
	if mode.mixed() {
		update = parking.mixed
	}
	parkedAt := checkedPageTraceLength(sender)
	if answer := sender.answer(t, sendCheckedPageUpdate(t, sender, "parked "+string(mode), update, false)); answer != editNotStored {
		t.Fatalf("the room answered an update that parks %s, want not-stored: its parked part waits unjudged", answer)
	}
	requireCheckedPageOpen(t, sender, "the sender")
	if asked := checkedPageSyncStep1sRead(sender, parkedAt); asked != 0 {
		t.Fatalf("the room asked the sender for its state %d times before the parked part was judged, want none", asked)
	}
	want := checkedPageCopy(t, state, checkedPageControlClient)
	if mode.mixed() {
		checkedPageApply(t, want, parking.valid)
	}
	s.requireRooms(t, id, want, "once the update parked")
	stored := logCheckedPageRows(t, s.pair.database, id, "once the update parked")
	if len(stored) == len(rows) || !checkedPageStoredHolds(t, s.pair.database, id, checkedPageInvalidClient) {
		t.Fatal("the parked update was not stored")
	}
	parkedText := s.apiText(t, id)
	if mode.mixed() && !strings.Contains(parkedText, checkedPageValidPart) {
		t.Fatalf("the API reads %q once the mixed frame parked, want its valid part", parkedText)
	}
	requireNoCheckedPageRefusal(t, id, s.pair.a, s.pair.b)

	if mode == mixedSenderGone {
		socket := sender.current()
		_ = socket.conn.Close()
		testwait.Receive(t, "the sender's socket to stop", socket.stopped)
	}
	if mode.restartsBeforeP() {
		s.restartHeads(t)
		s.requireRooms(t, id, want, "after the restart, before the predecessor")
		sender = openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
		onA = openStatusPeer(t, s.pair.a, "bob", id)
		onB = openStatusPeer(t, s.pair.b, "carol", id)
	}
	supplier := onA
	switch mode {
	case predecessorFromB:
		supplier = onB
	case predecessorFromTheSender:
		supplier = sender
	}
	if answer := supplier.answer(t, sendCheckedPageUpdate(t, supplier, "P", parking.predecessor, true)); answer != editAcknowledged {
		t.Fatalf("the room answered the predecessor %s, want acknowledged", answer)
	}
	checkedPageApply(t, want, parking.predecessor)
	s.requireRooms(t, id, want, "once the predecessor arrived")
	for _, page := range []*statusPeer{onA, onB} {
		awaitCheckedPageDoc(t, page.doc, want, page.login+"'s document, open since before the predecessor")
		requireCheckedPageOpen(t, page, page.login)
	}
	if mode != mixedSenderGone && !mode.restartsBeforeP() {
		// The socket the room answered 0 is still open on the room that parked its frame: the
		// landing's refusal asks it for its state again.
		testwait.Until(t, "the room to ask the sender it answered 0 for its state again", func() (int, bool) {
			asked := checkedPageSyncStep1sRead(sender, parkedAt)
			return asked, asked > 0
		})
	}
	if mode != mixedSenderGone {
		requireCheckedPageOpen(t, sender, "the sender")
	}
	text := s.apiText(t, id)
	if !strings.Contains(text, checkedPagePredecessorText) || (mode.mixed() && !strings.Contains(text, checkedPageValidPart)) {
		t.Fatalf("the API reads %q once the predecessor arrived, want the predecessor's text and the valid part", text)
	}
	fields := checkedPageOneLog(t, id, checkedPageParkedLog, "bullet_list", s.pair.a, s.pair.b)
	if fields["clock"] != "0" {
		t.Fatalf("the refusal line names clock %q, want the parked part's first clock, 0: %v", fields["clock"], fields)
	}

	// The page that sent P was not closed by the later refusal: it writes again on its socket.
	after := supplier.send(t, "Written after the refusal.")
	if answer := supplier.answer(t, after); answer != editAcknowledged {
		t.Fatalf("the page that sent the predecessor had its next edit answered %s, want acknowledged", answer)
	}
	checkedPageApply(t, want, after.update)
	requireCheckedPageOpen(t, supplier, "the page that sent the predecessor")
	s.requireRooms(t, id, want, "after the edit that followed the refusal")
	requireCheckedPageLogCount(t, s, id, checkedPageParkedLog, 1)

	s.restartHeads(t)
	s.requireRooms(t, id, want, "after the restart that followed the refusal")
	logCheckedPageRows(t, s.pair.database, id, "after the restart that followed the refusal")
	if checkedPageStoredHolds(t, s.pair.database, id, checkedPageInvalidClient) {
		t.Fatal("a stored row still holds a struct of the refused client")
	}
	text = s.apiText(t, id)
	if !strings.Contains(text, checkedPagePredecessorText) || (mode.mixed() && !strings.Contains(text, checkedPageValidPart)) {
		t.Fatalf("the API reads %q after the restart, want the predecessor's text and the valid part", text)
	}
}

// ───── ordinary edits on real processes ──────────────────────────────────────

// A page on A sends an attribute urgency="high" on a paragraph, a core node, though an ask declares
// an attribute of that name, and an unknown entry inside the object payload of a proofComment
// mark. Each applies, is stored and kept in the real stored load, and reaches the rooms and the
// pages on both processes.
func TestCarriedAttributesFromAPageAreKept(t *testing.T) {
	t.Parallel()
	s := newCheckedPageStack(t)
	for _, row := range []struct {
		name   string
		change func(*testing.T, *crdt.Doc) []byte
		kept   func(*testing.T, *crdt.Doc)
	}{
		{
			name: "core-attribute-a-typed-block-declares",
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageAttribute(t, doc, "urgency", "high")
			},
			kept: func(t *testing.T, stored *crdt.Doc) {
				if got, ok := checkedPageElement(t, stored, "paragraph").GetAttribute("urgency"); !ok || got != "high" {
					t.Fatalf("the stored paragraph holds urgency=%q (%t), want \"high\"", got, ok)
				}
			},
		},
		{
			name: "unknown-entry-in-a-comment-payload",
			change: func(t *testing.T, doc *crdt.Doc) []byte {
				return checkedPageMark(t, doc, "proofComment", map[string]any{
					"id": "carried-comment", "by": "user:" + dispatchTestLogin, "entryOfANewerEditor": map[string]any{"kept": true},
				})
			},
			kept: func(t *testing.T, stored *crdt.Doc) {
				text := crafted.FirstText(stored.GetXmlFragment("prosemirror"))
				if text == nil {
					t.Fatal("the stored document holds no text")
				}
				for _, op := range text.ToDelta() {
					if payload, ok := op.Attributes["proofComment"].(map[string]any); ok {
						if _, has := payload["entryOfANewerEditor"]; has {
							return
						}
					}
				}
				t.Fatalf("the stored text dropped the unknown entry inside proofComment: %+v", text.ToDelta())
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			id, _ := s.document(t, checkedPageSeed)
			page := openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
			onB := openStatusPeer(t, s.pair.b, "bob", id)
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			rows := logCheckedPageRows(t, s.pair.database, id, "before the update")
			update := row.change(t, checkedPageCopy(t, state, checkedPageValidClient))
			want := checkedPageCopy(t, state, checkedPageControlClient)
			checkedPageApply(t, want, update)
			if answer := page.answer(t, sendCheckedPageUpdate(t, page, row.name, update, true)); answer != editAcknowledged {
				t.Fatalf("the room answered the update %s, want acknowledged", answer)
			}
			requireCheckedPageOpen(t, page, "the sender")
			s.requireRooms(t, id, want, "after the update")
			row.kept(t, checkedPageStored(t, s.pair.database, id))
			if _, err := docs.StoredTreeForTest(context.Background(), s.pair.database, id); err != nil {
				t.Fatalf("the real stored tree read refused the carried attribute: %v", err)
			}
			awaitCheckedPageDoc(t, onB.doc, want, "the page on B")
			requireCheckedPageOpen(t, onB, "the page on B")
			if stored := logCheckedPageRows(t, s.pair.database, id, "after the update"); len(stored) == len(rows) {
				t.Fatal("the update was not stored")
			}
			requireNoCheckedPageRefusal(t, id, s.pair.a, s.pair.b)
			s.apiText(t, id)
		})
	}
}

// An ask admits any block type, not only its declared paragraph+ bullet_list? reading* rule. A
// page on A inserts a callout inside an ask: it applies without refusal, is stored and kept in a
// fresh load and in the API read, and reaches the rooms and the page on B.
func TestACalloutInsideAnAskAppliesOnBothProcesses(t *testing.T) {
	t.Parallel()
	s := newCheckedPageStack(t)
	id, _ := s.document(t, "Earlier.\n\n:::ask{#decide}\nQuestion.\n:::\n")
	page := openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
	onB := openStatusPeer(t, s.pair.b, "bob", id)
	state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
	rows := logCheckedPageRows(t, s.pair.database, id, "before the callout inside ask")
	writer := checkedPageCopy(t, state, checkedPageValidClient)
	ask := checkedPageElement(t, writer, "ask")
	update := docspeer.Transact(writer, func(txn *crdt.Transaction) {
		callout := crdt.NewYXmlElement("callout")
		ask.InsertElement(txn, ask.Len(), callout)
		callout.SetAttribute(txn, pmdoc.BlockIDAttr, "ask-callout")
		paragraph := crdt.NewYXmlElement("paragraph")
		callout.InsertElement(txn, 0, paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, "Inside the ask.", nil)
	})
	want := checkedPageCopy(t, state, checkedPageControlClient)
	checkedPageApply(t, want, update)
	if answer := page.answer(t, sendCheckedPageUpdate(t, page, "callout-in-ask", update, true)); answer != editAcknowledged {
		t.Fatalf("the room answered the callout inside an ask %s, want acknowledged", answer)
	}
	requireCheckedPageOpen(t, page, "the sender")
	s.requireRooms(t, id, want, "after the callout inside an ask")
	stored := checkedPageStored(t, s.pair.database, id)
	storedAsk := checkedPageElement(t, stored, "ask")
	if checkedPageElement(t, stored, "callout") == nil || !strings.Contains(storedAsk.ToXML(), "<callout") {
		t.Fatalf("the stored ask lost the callout: %s", storedAsk.ToXML())
	}
	if _, err := docs.StoredTreeForTest(context.Background(), s.pair.database, id); err != nil {
		t.Fatalf("the real stored tree read refused the callout inside an ask: %v", err)
	}
	awaitCheckedPageDoc(t, onB.doc, want, "the page on B")
	requireCheckedPageOpen(t, onB, "the page on B")
	if after := logCheckedPageRows(t, s.pair.database, id, "after the callout inside an ask"); len(after) == len(rows) {
		t.Fatal("the callout inside an ask was not stored")
	}
	requireNoCheckedPageRefusal(t, id, s.pair.a, s.pair.b)
	if got := s.apiText(t, id); !strings.Contains(got, "Inside the ask.") {
		t.Fatalf("the API read dropped the callout inside the ask: %q", got)
	}
}

// From a table with one header row and two body rows, two clients build from one base state one
// update that deletes the first body row and one that deletes the second; each alone leaves the
// document valid, and merged they leave a table with no body row, which the read refuses. Two pages
// send them, both on A and then one on A and one on B, the second once its page holds the first,
// so its process judges it on a room that lost the first body row already: neither is refused and
// no page closes, and each room, the real stored load and the API read agree across both processes
// with the Yjs merge of the two updates (equality against an earlier build runs in
// twobuild_page_update_check_test.go).
func TestTwoConcurrentRowDeletionsApplyAsAtMain(t *testing.T) {
	t.Parallel()
	// Each variant runs on a document of its own, so both run on the one stack.
	s := newCheckedPageStack(t)
	for _, twoProcesses := range []bool{false, true} {
		t.Run(fmt.Sprintf("two-processes=%t", twoProcesses), func(t *testing.T) {
			id, _ := s.document(t, checkedPageTableSeed)
			first := openStatusPeer(t, s.pair.a, dispatchTestLogin, id)
			target := s.pair.a
			if twoProcesses {
				target = s.pair.b
			}
			second := openStatusPeer(t, target, "bob", id)
			// The rooms are read through pages admitted before the deletions: a page admitted
			// after them would be refused for the table's missing body row.
			rooms := []*docstest.Peer{checkedPageRoom(t, s.pair.a, id), checkedPageRoom(t, s.pair.b, id)}
			state := crdt.EncodeStateAsUpdateV1(first.doc, nil)
			updates, want := checkedPageBuildRowDeletions(t, state)
			afterFirst := checkedPageCopy(t, state, checkedPageControlClient)
			checkedPageApply(t, afterFirst, updates[0])
			rows := logCheckedPageRows(t, s.pair.database, id, "before the deletions")
			for i, page := range []*statusPeer{first, second} {
				if i == 1 {
					awaitCheckedPageDoc(t, second.doc, afterFirst, "bob's page before his deletion")
				}
				if answer := page.answer(t, sendCheckedPageUpdate(t, page, fmt.Sprintf("deletion of body row %d", i+1), updates[i], true)); answer != editAcknowledged {
					t.Fatalf("the room answered the deletion of body row %d %s, want acknowledged", i+1, answer)
				}
			}
			for _, page := range []*statusPeer{first, second} {
				awaitCheckedPageDoc(t, page.doc, want, page.login+"'s document")
				requireCheckedPageOpen(t, page, page.login)
			}
			for i, room := range rooms {
				awaitCheckedPageDoc(t, room.Doc, want, fmt.Sprintf("the room on %s", []string{"A", "B"}[i]))
				requireCheckedPageSame(t, checkedPageRoomDoc(t, room), want, "the room's answer")
				requireCheckedPageOpenPeer(t, room, "the room's page")
			}
			requireCheckedPageSame(t, checkedPageStored(t, s.pair.database, id), want, "the real stored load")
			if after := logCheckedPageRows(t, s.pair.database, id, "after the deletions"); len(after) == len(rows) {
				t.Fatal("the deletions were not stored")
			}
			requireNoCheckedPageRefusal(t, id, s.pair.a, s.pair.b)
			statusA, codeA := checkedPageAPI(t, s.pair.a, id)
			statusB, codeB := checkedPageAPI(t, s.pair.b, id)
			t.Logf("the merged header-only table API answers: A=%d %s, B=%d %s", statusA, codeA, statusB, codeB)
			if statusA != http.StatusConflict || codeA != "DOC_SCHEMA" || statusB != statusA || codeB != codeA {
				t.Fatalf("A answers %d %q and B %d %q, want 409 DOC_SCHEMA on both, the answer to a header-only table", statusA, codeA, statusB, codeB)
			}
		})
	}
}
