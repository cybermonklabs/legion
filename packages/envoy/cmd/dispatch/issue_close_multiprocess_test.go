//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (p *dispatchProcess) patchIssueStatus(t *testing.T, issueKey, status string) {
	t.Helper()
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issueKey, fmt.Sprintf(`{"status":%q}`, status), http.StatusOK)
}

func requireEnded(t *testing.T, editor *docstest.Peer, what string, process *dispatchProcess) {
	t.Helper()
	select {
	case <-editor.Ended:
	case <-testwait.Context(t).Done():
		t.Fatalf("%s: the socket stayed open.\nThat process's output:\n%s", what, process.Output.String())
	}
}

func reconnectWithScope(t *testing.T, process *dispatchProcess, login, artifactID, scope, what string) *docstest.Peer {
	t.Helper()
	editor := process.reconnectEditor(t, login, artifactID)
	if granted := authenticateEditor(t, editor); granted != scope {
		t.Fatalf("%s: the room granted %q, want %q", what, granted, scope)
	}
	return editor
}

func TestClosingAndReopeningAnIssueChangesEveryProcessesRooms(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "SHUT")
	pair.a.createProject(t, project, "Closed across processes")
	issueKey, artifactID := pair.b.createIssueIn(t, project, "Closed on the other process", "before")

	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "before\n")
	alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "before\n")
	if scope := authenticateEditor(t, alice); scope != "read-write" {
		t.Fatalf("alice's tab on A on an open issue was granted %q, want read-write", scope)
	}
	bobEndedBeforeClose := peerEnded(bob)

	pair.b.patchIssueStatus(t, issueKey, "done")
	requireEnded(t, alice,
		"closing the issue through B left alice's tab on A connected to a room that still takes edits on the closed issue", pair.a)
	if bobEndedBeforeClose {
		t.Fatalf("bob's tab on B was disconnected before the close (close code %d), so the close cannot be shown closing it; %s",
			bob.CloseCode(), pair.roomCloses(t, artifactID))
	}
	requireEnded(t, bob, "closing the issue through B left bob's tab on B connected", pair.b)

	alice = reconnectWithScope(t, pair.a, "alice", artifactID, "readonly", "alice's tab on A, reconnected after the close")
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "readonly", "bob's tab on B, reconnected after the close")
	closedHead := storedHead(t, pair, artifactID)
	if err := typeAtEnd(alice, "zzz"); err != nil {
		t.Fatalf("alice's keystroke on the closed issue: %v", err)
	}
	held, err := roomRendering(t, alice)
	if err != nil {
		t.Fatalf("read A's room after alice's keystroke on the closed issue: %v", err)
	}
	if strings.Contains(held, "zzz") {
		t.Errorf("A's room took alice's keystroke on the closed issue: it holds %q", held)
	}
	if head := storedHead(t, pair, artifactID); head != closedHead {
		t.Errorf("the document moved from update %d to %d after the close: an update on a closed issue was stored", closedHead, head)
	}

	pair.a.patchIssueStatus(t, issueKey, "todo")
	requireEnded(t, alice, "reopening the issue through A left alice's read-only tab on A connected", pair.a)
	requireEnded(t, bob,
		"reopening the issue through A left bob's read-only tab on B connected, so it cannot edit the reopened issue", pair.b)
	alice = reconnectWithScope(t, pair.a, "alice", artifactID, "read-write", "alice's tab on A, reconnected after the reopen")
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "read-write", "bob's tab on B, reconnected after the reopen")
	for _, edit := range []struct {
		who    string
		editor *docstest.Peer
		text   string
	}{{"alice on A", alice, "typed-a"}, {"bob on B", bob, "typed-b"}} {
		if err := typeAtEnd(edit.editor, edit.text); err != nil {
			t.Fatalf("%s's keystroke on the reopened issue: %v", edit.who, err)
		}
		pair.waitStoredHolds(t, artifactID, edit.text, 5*time.Second, edit.who+"'s keystroke on the reopened issue")
	}
}

type documentAsk struct {
	ID      string      `json:"id"`
	BlockID *string     `json:"block_id"`
	Author  model.Actor `json:"author"`
}

func (p *dispatchProcess) askOfBlock(t *testing.T, issueKey, blockID string) (documentAsk, bool) {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks", "", http.StatusOK)
	var asks []documentAsk
	if err := json.Unmarshal(answer, &asks); err != nil {
		t.Fatalf("decode the document's asks: %v: %s", err, answer)
	}
	for _, ask := range asks {
		if ask.BlockID != nil && *ask.BlockID == blockID {
			return ask, true
		}
	}
	return documentAsk{}, false
}

func (p *dispatchProcess) readAsk(t *testing.T, askID string) model.Ask {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/asks/"+askID, "", http.StatusOK)
	var read struct {
		Ask model.Ask `json:"ask"`
	}
	if err := json.Unmarshal(answer, &read); err != nil {
		t.Fatalf("decode the ask: %v: %s", err, answer)
	}
	return read.Ask
}

func requireAskWithdrawn(t *testing.T, p *dispatchProcess, issueKey, askID, when string) {
	t.Helper()
	ask := p.readAsk(t, askID)
	if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != "withdrawn" ||
		ask.Resolution.Reason != "Withdrawn by the close of "+issueKey+"." {
		t.Fatalf("%s: the ask reads %s with resolution %+v, want it withdrawn by the close of %s", when, ask.State, ask.Resolution, issueKey)
	}
}

func (p *dispatchProcess) newestVersionNumber(t *testing.T, artifactID string) int {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID, "", http.StatusOK)
	var artifact struct {
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(answer, &artifact); err != nil {
		t.Fatalf("decode the document: %v: %s", err, answer)
	}
	newest := 0
	for _, version := range artifact.Versions {
		newest = max(newest, version.Number)
	}
	return newest
}

func (p *dispatchProcess) readVersionMarkdown(t *testing.T, artifactID string, number int) string {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number), "", http.StatusOK)
	var version struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(answer, &version); err != nil {
		t.Fatalf("decode version %d of the document: %v: %s", number, err, answer)
	}
	return version.Markdown
}

const closingAskSpec = "Context\n\n:::ask{#ship-it urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

const closingAskStateless = `#ship-it urgency="med" multiple="false"}`

const closedSettlementWithin = 4 * time.Minute

const multiprocessResumptionPeriod = 5 * time.Second

func fastSettlementResumption() map[string]string {
	return map[string]string{"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": multiprocessResumptionPeriod.String()}
}

func agePendingSettlement(t *testing.T, pair *dispatchPair, artifactID string) bool {
	t.Helper()
	aged, err := pair.database.Pool.Exec(t.Context(), `
		update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("age the document's pending settlement: %v", err)
	}
	return aged.RowsAffected() == 1
}

type closingAskIssue struct {
	key, artifactID, askID string
	bob                    *docstest.Peer
}

func openClosingAskIssue(t *testing.T, pair *dispatchPair, project, title string) closingAskIssue {
	t.Helper()
	issueKey, artifactID := pair.a.createIssueIn(t, project, title, closingAskSpec)
	var askID string
	testwait.Until(t, "A's settlement to make an ask of the spec's ask block", func() (fmt.Stringer, bool) {
		ask, found := pair.a.askOfBlock(t, issueKey, "ship-it")
		askID = ask.ID
		return pair.a.Output, found
	})
	waitForSettlementOwed(t, pair.database, artifactID, false)
	if ask := pair.b.readAsk(t, askID); ask.State != "open" {
		t.Fatalf("the decision's ask reads %s before the close, want open", ask.State)
	}

	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, storedText(t, pair, artifactID))
	if scope := authenticateEditor(t, bob); scope != "read-write" {
		t.Fatalf("bob's tab on B on an open issue was granted %q, want read-write", scope)
	}
	if err := typeAtEnd(bob, " late"); err != nil {
		t.Fatalf("bob's keystroke before the close: %v", err)
	}
	pair.waitStoredHolds(t, artifactID, "Context late", 5*time.Second, "bob's keystroke before the close")
	if peerEnded(bob) {
		t.Fatalf("bob's tab on B was disconnected before the close (close code %d), so the close cannot be shown closing it; %s",
			bob.CloseCode(), pair.roomCloses(t, artifactID))
	}
	return closingAskIssue{key: issueKey, artifactID: artifactID, askID: askID, bob: bob}
}

func (p *dispatchPair) waitForNoSettlementOwedWithin(t *testing.T, artifactID string, within time.Duration, what string) {
	t.Helper()
	untilWithin(t, within, 500*time.Millisecond, what+" to owe no settlement", func() (lazyText, bool) {
		return func() string {
			return fmt.Sprintf("the resumptions armed it at %v on A and at %v on B:\n%s",
				p.a.roomCounters(t, artifactID).SettlementResumptions, p.b.roomCounters(t, artifactID).SettlementResumptions, p.buffers())
		}, !settlementOwed(t, p.database, artifactID)
	})
}

func decodeAuthors(t *testing.T, version int, authors string) []model.Actor {
	t.Helper()
	var credited []model.Actor
	if err := json.Unmarshal([]byte(authors), &credited); err != nil {
		t.Fatalf("decode the authors of version %d: %v: %s", version, err, authors)
	}
	return credited
}

func TestClosingAnIssueOnOneProcessWithdrawsItsAskAndFreezesTheOtherProcessesRoomUntilItsReopen(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const settleDelay = 2 * time.Second
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), settleDelay, settleDelay)
	project := uniqueProjectKey(t, "WDRN")
	pair.a.createProject(t, project, "Asks of a closed issue across processes")
	issue := openClosingAskIssue(t, pair, project, "Closed with an open ask")
	issueKey, artifactID, askID, bob := issue.key, issue.artifactID, issue.askID, issue.bob

	pair.a.patchIssueStatus(t, issueKey, "done")
	versionBefore, markdownBefore, authorsBefore := latestVersion(t, pair.database, artifactID)
	if !strings.Contains(markdownBefore, "Context late") ||
		!slices.ContainsFunc(decodeAuthors(t, versionBefore, authorsBefore), model.Actor{Kind: "user", ID: "bob"}.SameAs) {
		t.Fatalf("version %d, the one the close left, does not hold bob's keystroke credited to him: it credits %s and reads:\n%s",
			versionBefore, authorsBefore, markdownBefore)
	}
	requireEnded(t, bob, "closing the issue through A left bob's tab on B connected", pair.b)
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "readonly", "bob's tab on B, reconnected after the close")
	requireAskWithdrawn(t, pair.b, issueKey, askID, "after the close")
	requireClosedText := func(what, text string) {
		t.Helper()
		if !strings.Contains(text, "Context late") || !strings.Contains(text, closingAskStateless) {
			t.Fatalf("%s of the closed issue does not hold bob's keystroke and the ask block with no state:\n%s", what, text)
		}
	}
	room, err := roomRendering(t, bob)
	if err != nil {
		t.Fatalf("read B's room after the close: %v", err)
	}
	requireClosedText("B's room", room)
	requireClosedText(fmt.Sprintf("version %d", versionBefore), markdownBefore)
	pair.waitForNoSettlementOwedWithin(t, artifactID, closedSettlementWithin, "the closed issue's spec")
	requireAskWithdrawn(t, pair.a, issueKey, askID, "once the closed issue's spec settled")
	requireAskWithdrawn(t, pair.b, issueKey, askID, "once the closed issue's spec settled")
	requireClosedText("the stored document", storedText(t, pair, artifactID))
	if version, markdown, _ := latestVersion(t, pair.database, artifactID); version != versionBefore {
		t.Fatalf("the closed issue's spec settled to version %d, want %d, the one the close left: a close changes no word of it\n%s", version, versionBefore, markdown)
	}

	pair.b.patchIssueStatus(t, issueKey, "todo")
	if ask := pair.a.readAsk(t, askID); ask.State != "open" || ask.Resolution != nil {
		t.Fatalf("the reopen left the ask %s with resolution %+v, want it open again with none", ask.State, ask.Resolution)
	}
	requireEnded(t, bob, "reopening the issue through B left bob's read-only tab on B connected", pair.b)
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "read-write", "bob's tab on B, reconnected after the reopen")
	if reopened, err := roomRendering(t, bob); err != nil || !strings.Contains(reopened, closingAskStateless) {
		t.Fatalf("B's room of the reopened issue does not hold the ask block with no state (%v):\n%s", err, reopened)
	}
	if err := typeAtEnd(bob, " again"); err != nil {
		t.Fatalf("bob's keystroke on the reopened issue: %v", err)
	}
	pair.waitStoredHolds(t, artifactID, "Context late again", 5*time.Second, "bob's keystroke on the reopened issue")
	waitForSettlementOwed(t, pair.database, artifactID, false)
	if ask := pair.b.readAsk(t, askID); ask.State != "open" {
		t.Fatalf("the reopened document's settlement left the ask %s, want open", ask.State)
	}
}

func TestTheRunningServersSettleAClosedIssuesDocument(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const settleDelay = 2 * time.Second
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), settleDelay, settleDelay)
	project := uniqueProjectKey(t, "STLD")
	pair.a.createProject(t, project, "Closed issues' documents settle")
	issue := openClosingAskIssue(t, pair, project, "Settled while closed")

	closed := time.Now()
	pair.a.patchIssueStatus(t, issue.key, "done")
	before := pair.a.newestVersionNumber(t, issue.artifactID)
	if before == 0 {
		t.Fatalf("A reads no version of the spec after the close, so no version after it can be told from one before it")
	}
	requireAskWithdrawn(t, pair.a, issue.key, issue.askID, "after the close")
	late, err := pmdoc.Parse("Stored after the close.\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := docs.AppendStoredChangeForTest(t.Context(), pair.database, issue.artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, late.Children...)
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatalf("store an edit that reached the store after the close: %v", err)
	}
	if !settlementOwed(t, pair.database, issue.artifactID) {
		t.Fatalf("the edit stored after the close left the spec owing no settlement, so no settlement on the closed issue has anything to write")
	}
	agePendingSettlement(t, pair, issue.artifactID)
	pair.waitForNoSettlementOwedWithin(t, issue.artifactID, closedSettlementWithin, "the closed issue's spec")
	newest := pair.a.newestVersionNumber(t, issue.artifactID)
	if newest <= before {
		t.Fatalf("the closed issue's spec owes no settlement, yet A reads version %d as its newest, the close having left %d", newest, before)
	}
	if markdown := pair.a.readVersionMarkdown(t, issue.artifactID, newest); !strings.Contains(markdown, "Context late") ||
		!strings.Contains(markdown, "Stored after the close.") || !strings.Contains(markdown, closingAskStateless) {
		t.Fatalf("version %d of the closed issue's spec, as A reads it, does not hold bob's keystroke, the edit stored after the close and the ask block with no state:\n%s",
			newest, markdown)
	}
	requireAskWithdrawn(t, pair.a, issue.key, issue.askID, "once the closed issue's spec settled")
	requireAskWithdrawn(t, pair.b, issue.key, issue.askID, "once the closed issue's spec settled")
	t.Logf("the spec settled %v after the close; the resumptions armed it at %v on A and at %v on B", time.Since(closed),
		pair.a.roomCounters(t, issue.artifactID).SettlementResumptions, pair.b.roomCounters(t, issue.artifactID).SettlementResumptions)
}

func TestAnAskBlockKeepsItsAuthorWhenAnotherProcessSettlesIt(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), 0, 10*time.Minute)
	project := uniqueProjectKey(t, "ASKA")
	pair.b.createProject(t, project, "Ask authors across processes")
	issueKey, artifactID := pair.b.createIssueIn(t, project, "Bob asks on B", "Intro.")

	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "Intro.\n")
	const blockID = "ask-bob-region"
	head := storedHead(t, pair, artifactID)
	appendMarkdown(t, bob, ":::ask{#"+blockID+` urgency="med" multiple="false"}`+"\nWhich region goes first?\n:::\n")
	pair.waitStoredPast(t, artifactID, head, 10*time.Second, "bob's ask block")
	if answer := pair.b.send(t, http.MethodPost, editPath(artifactID), editBody(t, "Intro.", "Intro, edited.", "", false), asUser("alice")); answer.status != http.StatusOK {
		t.Fatalf("alice's edit through B after bob's ask block: %v", answer)
	}
	if _, found := pair.b.askOfBlock(t, issueKey, blockID); found {
		t.Fatalf("B already settled bob's ask block, so no other process is left to settle it")
	}
	pair.b.kill(t)

	if !agePendingSettlement(t, pair, artifactID) {
		t.Fatalf("B left no pending settlement for the document, so there is nothing for A to resume")
	}
	var author model.Actor
	untilWithin(t, 150*time.Second, 500*time.Millisecond, "A to make the ask of bob's block once its settlement is due for resumption", func() (fmt.Stringer, bool) {
		ask, found := pair.a.askOfBlock(t, issueKey, blockID)
		author = ask.Author
		return pair.a.Output, found
	})
	if author.Kind != "user" || author.ID != "bob" {
		t.Fatalf("A's resumed settlement made the ask of bob's block with author %+v, want bob (user), who wrote it on B; A's resumptions armed the document's settlement at %v",
			author, pair.a.roomCounters(t, artifactID).SettlementResumptions)
	}
}
