package claudebridge

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// handoffRecorded is a person's Send of a claude-envoy that records each handoff in Dispatch: its
// line is marked handoff_record.
func handoffRecorded(id, uuid, content string) map[string]any {
	line := marked(id, uuid, content)
	line["handoff_record"] = true
	return line
}

// handoffReceipts opens the receipts connection such a claude-envoy opens, whose opening line
// lists the handoff lines among those it reads.
func (r *rig) handoffReceipts(id string) *inboxClient {
	r.t.Helper()
	c := r.dialInbox()
	c.writeLine(map[string]any{"kind": "receipts", "id": id, "reads": []string{codeTranscriptUnread, "rehand", "handoff"}})
	return c
}

// handoffLine reads c's receipts lines, past every other one, until the handoff line of the Send
// id, uuid.
func (c *inboxClient) handoffLine(id, uuid string) {
	c.t.Helper()
	for {
		line := c.lineFor("the handoff line of " + id)
		if line.Kind != "handoff" {
			continue
		}
		if line.ID != id || line.UUID != uuid {
			c.t.Fatalf("the handoff line %+v, want one of %s/%s", line, id, uuid)
		}
		return
	}
}

// handoffRefusedAck is the ack such a claude-envoy writes in place of the handoff line's where
// Dispatch refuses the Send's handoff record for good.
func handoffRefusedAck(id, uuid string) map[string]any {
	return map[string]any{"kind": "ack", "id": id, "uuid": uuid, "of": "handoff_refused"}
}

// handoffRefusedLine reads c's next receipts line, which must be the refused line of the Send id,
// uuid, its refusal number count, as the bridge sends it once its client reports that Dispatch
// refused the Send's handoff record: with words of its own as its error, and with no withdrawal
// and no drop, since no Stop withdrew the Send and Claude Code never had it.
func (c *inboxClient) handoffRefusedLine(id, uuid string, count int) {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		c.t.Fatal(err)
	}
	data, err := c.answers.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("no refused line of %s within 5s: %q, %v; the bridge logged:\n%s", id, data, err, c.log)
	}
	var line receiptLine
	if err := json.Unmarshal(data, &line); err != nil {
		c.t.Fatalf("the receipts connection sent %q: %v", data, err)
	}
	if line.Kind != JournalAckRefused || line.ID != id || line.UUID != uuid || line.Count != count || line.Error == "" || line.Error == refusedReason || line.Withdrawn || line.Drop != "" {
		c.t.Fatalf("the receipts line %s, want the refused line of %s/%s, refusal %d, saying why, with no withdrawal and no drop", bytes.TrimSpace(data), id, uuid, count)
	}
}

// plainRefusal is whether answer refuses the Send id with words of its own and no code, drop or
// row: no take, and no hold.
func plainRefusal(answer wireLine, id string) bool {
	return answer == (wireLine{ID: id, Error: answer.Error}) && answer.Error != ""
}

// A person's Send whose line is marked handoff_record goes to Claude Code only once its client
// acknowledges the bridge's handoff line of it, which the client sends once Dispatch holds the
// record: until then nothing is written, and a receipts connection opened during the wait gets the
// line too. A Send queued behind it waits with it, and is asked for its own record only once it is
// next. A line of a client that records no handoff goes on unasked. A bridge that hands a marked
// line over unasked lets a gone session's Send read "Not delivered" though Claude Code took it.
func TestASendMarkedHandoffRecordGoesToClaudeCodeOnlyOnceItsHandoffIsRecorded(t *testing.T) {
	files := &journalFiles{}
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	first := r.handoffReceipts("first")
	inbox := r.dialInbox()
	inbox.writeLine(handoffRecorded("send", dispatchUUID, sendScript))
	first.handoffLine("send", dispatchUUID)
	later := r.dialInbox()
	later.writeLine(handoffRecorded("later", otherUUID, sendScript))
	opened := r.handoffReceipts("opened while the Send waits")
	opened.handoffLine("send", dispatchUUID)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(r.recorded()) != 0 }) {
		t.Fatalf("the bridge wrote a frame before its handoff is recorded:\n%s", claudeRead(r.recorded()))
	}
	opened.writeLine(map[string]string{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": "handoff"})
	r.takenOnceSynced(inbox, "send")
	first.handoffLine("later", otherUUID)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(otherUUID) != 0 }) {
		t.Fatalf("the bridge wrote the later Send before its handoff is recorded:\n%s", claudeRead(r.recorded()))
	}
	first.writeLine(map[string]string{"kind": "ack", "id": "later", "uuid": otherUUID, "of": "handoff"})
	r.takenOnceSynced(later, "later")
	unasked := r.dialInbox()
	unasked.writeLine(marked("unasked", settledUUID, sendScript))
	r.takenOnceSynced(unasked, "unasked")
	writtenInOrder(t, r, dispatchUUID, otherUUID, settledUUID)
}

// A Send marked handoff_record that its client wrote behind a frame Claude Code reports nothing of
// is saved behind that undecided input with its mark: the held record the next bridge hands the
// frame over from (restoreHeld) carries handoff_record beside take_receipts. The frame is one a
// Claude Code of unknown version ended its step on without echoing or writing it, which the read
// after that step left undecided before its bound (quietScript). A record without the mark would
// let that bridge write the Send without asking for its handoff record.
func TestASendMarkedHandoffRecordSavedBehindUndecidedInputKeepsItsMark(t *testing.T) {
	r := quietRig(t, &advanceClock{}, func(cfg *Config) { cfg.Held = &fakeHeld{} })
	w := r.idleWatch()
	chain := r.dialInbox()
	quietFrame(t, r, w, chain, "frozen", dispatchUUID, quietScript)
	chain.writeLine(handoffRecorded("send", otherUUID, sendScript))
	r.logged("Envoy delivery send waits behind an input Claude Code has not decided")
	chain.answeredUndecidedWithin("send")
	if record := r.journalHolds(JournalHeld, otherUUID); record == nil || !record.ReceiptRequired || !record.HandoffRecord {
		t.Fatalf("the journal holds %+v of the Send, want its saved frame marked take_receipts and handoff_record", record)
	}
}

// The restart hands a Send an earlier bridge saved behind undecided input over from its held
// record, and where that record carries handoff_record it asks for the Send's handoff record first,
// as the earlier bridge would have: the receipts connection gets the handoff line, nothing is
// written until a client acknowledges it, and the saved frame is written once after the ack. A
// restart that drops the mark writes the Send unasked, so a gone session's Send reads as never
// handed over though Claude Code took it.
func TestARestartAsksForTheHandoffRecordOfASavedSendBeforeItHandsItOver(t *testing.T) {
	line, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{
		{Kind: JournalHeld, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Line: line, ReceiptRequired: true, HandoffRecord: true},
		{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID},
	}
	r := restartRig(t, &journalFiles{}, nil, readAhead, seed, nil, "-p", "--resume", sessionID)
	r.logged("the restart hands Envoy delivery send over once")
	receipts := r.handoffReceipts("receipts")
	receipts.handoffLine("send", dispatchUUID)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return userWritesIn(r.recorded()) != 0 }) {
		t.Fatalf("the restart wrote the saved Send before its handoff is recorded:\n%s", claudeRead(r.recorded()))
	}
	receipts.writeLine(map[string]string{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": "handoff"})
	r.waitFor("Claude Code to read the saved Send", func() bool { return r.writes(dispatchUUID) == 1 })
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) > 1 }) {
		t.Fatalf("Claude Code read the saved Send %d times, want once:\n%s", r.writes(dispatchUUID), claudeRead(r.recorded()))
	}
}

// A Send marked handoff_record whose client reports that Dispatch refused its handoff record for
// good, with the ack of handoff_refused in place of the handoff line's, never goes to Claude Code:
// its line is answered with a plain refusal, and the Send queued behind it is asked for its own
// record and goes on. A bridge that reads that ack as the handoff line's has Claude Code run a Send
// its person is told was given up.
func TestASendWhoseHandoffRecordDispatchRefusesIsRefusedAndTheQueueGoesOn(t *testing.T) {
	r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
	receipts := r.handoffReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(handoffRecorded("send", dispatchUUID, sendScript))
	receipts.handoffLine("send", dispatchUUID)
	later := r.dialInbox()
	later.writeLine(handoffRecorded("later", otherUUID, sendScript))
	receipts.writeLine(handoffRefusedAck("send", dispatchUUID))
	answer := inbox.lineFor("the answer to the Send whose handoff record Dispatch refused")
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("Claude Code read the Send whose handoff record Dispatch refused %d times, answered %+v:\n%s", n, answer, claudeRead(r.recorded()))
	}
	if !plainRefusal(answer, "send") {
		t.Fatalf("the Send whose handoff record Dispatch refused was answered %+v, want a plain refusal saying why", answer)
	}
	receipts.handoffLine("later", otherUUID)
	receipts.writeLine(map[string]string{"kind": "ack", "id": "later", "uuid": otherUUID, "of": "handoff"})
	r.takenOnceSynced(later, "later")
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("Claude Code read the refused Send %d times:\n%s", n, claudeRead(r.recorded()))
	}
	writtenInOrder(t, r, otherUUID)
}

// A Send an earlier bridge saved behind undecided input and answered undecided, whose handoff
// record Dispatch refuses once the restart asks for it, is refused on the receipts connection,
// where its client holds it, and the journal keeps that refusal: the next restart sends the refused
// line again until its client acknowledges it, never hands the saved frame over or asks for its
// handoff record again, and the Send that comes next goes to Claude Code. A refusal the journal
// does not keep has the next restart hand the saved frame over again.
func TestARefusedHandoffRecordOfASavedSendHoldsAcrossARestart(t *testing.T) {
	line, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{
		{Kind: JournalHeld, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Line: line, ReceiptRequired: true, HandoffRecord: true},
		{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID},
	}
	r := restartRig(t, &journalFiles{}, nil, readAhead, seed, nil, "-p", "--resume", sessionID)
	r.logged("the restart hands Envoy delivery send over once")
	receipts := r.handoffReceipts("receipts")
	receipts.handoffLine("send", dispatchUUID)
	receipts.writeLine(handoffRefusedAck("send", dispatchUUID))
	receipts.handoffRefusedLine("send", dispatchUUID, 1)
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("Claude Code read the saved Send whose handoff record Dispatch refused %d times:\n%s", n, claudeRead(r.recorded()))
	}
	again := r.restarted()
	after := again.handoffReceipts("after the restart")
	after.handoffRefusedLine("send", dispatchUUID, 1)
	after.writeLine(map[string]any{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": JournalAckRefused, "count": 1})
	again.logged("the refused line of Envoy delivery send is acknowledged")
	next := again.dialInbox()
	next.writeLine(marked("next", otherUUID, sendScript))
	again.takenOnceSynced(next, "next")
	if strings.Contains(again.log.String(), "the restart hands Envoy delivery send over once") || again.writes(dispatchUUID) != 0 {
		t.Fatalf("the next restart handed over the saved Send whose handoff record Dispatch refused; the bridge logged:\n%s\nClaude Code read:\n%s", again.log, claudeRead(again.recorded()))
	}
	writtenInOrder(t, again, otherUUID)
}

// siblingUUID is another attempt of the message of dispatchUUID: its family (uuidFamily) is that
// UUID's.
const siblingUUID = "33333333-3333-4333-8333-333333333334"

// An ack of handoff_refused retires only the attempt whose handoff record the bridge asked for,
// and only in its exact form: one that names another attempt of the Send's message under the same
// delivery id, one that names a Send queued behind it, one that carries a refusal number and one
// with no attempt retire nothing, and Claude Code reads nothing of the Send while it waits for its
// record; the exact ack then refuses it, and the Send behind it goes on. A bridge that retires any
// attempt of the message gives up a Send whose own record Dispatch may yet take.
func TestAHandoffRefusedAckOfAnotherAttemptOrNotInItsFormRetiresNothing(t *testing.T) {
	r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
	receipts := r.handoffReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(handoffRecorded("send", dispatchUUID, sendScript))
	receipts.handoffLine("send", dispatchUUID)
	later := r.dialInbox()
	later.writeLine(handoffRecorded("later", otherUUID, sendScript))
	counted := handoffRefusedAck("send", dispatchUUID)
	counted["count"] = 1
	unnamed := handoffRefusedAck("send", dispatchUUID)
	delete(unnamed, "uuid")
	for _, ack := range []map[string]any{handoffRefusedAck("send", siblingUUID), handoffRefusedAck("later", otherUUID), counted, unnamed} {
		receipts.writeLine(ack)
	}
	inbox.noAnswer()
	if n := userWritesIn(r.recorded()); n != 0 {
		t.Fatalf("Claude Code read %d Sends while the first waits for its handoff record:\n%s", n, claudeRead(r.recorded()))
	}
	receipts.writeLine(handoffRefusedAck("send", dispatchUUID))
	if answer := inbox.lineFor("the answer to the Send whose handoff record Dispatch refused"); !plainRefusal(answer, "send") {
		t.Fatalf("the Send whose handoff record Dispatch refused was answered %+v, want a plain refusal saying why; the bridge logged:\n%s", answer, r.log)
	}
	receipts.handoffLine("later", otherUUID)
	receipts.writeLine(map[string]string{"kind": "ack", "id": "later", "uuid": otherUUID, "of": "handoff"})
	r.takenOnceSynced(later, "later")
	writtenInOrder(t, r, otherUUID)
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("Claude Code read the refused Send %d times:\n%s", n, claudeRead(r.recorded()))
	}
}
