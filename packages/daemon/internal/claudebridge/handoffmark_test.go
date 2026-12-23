package claudebridge

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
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

// A person's Send marked handoff_record and rehand_uuid whose line Claude Code dropped for good at
// a prompt_check result comes again from its client: the bridge announces a row id of its own for
// it and, once the client acknowledges that row, asks for the Send's handoff record again, which
// Dispatch now refuses for good. The Send is refused and never written again, and nothing of it
// holds the queue: the person's Send G that then waits behind the next frame's running turn, past
// 20 s, is never reported held behind_undecided, and goes to Claude Code once that turn ends. A
// bridge that keeps the refused Send's row announcement reads it as a frame Claude Code may never
// take, and reports each later Send that waits 20 s behind a running turn held behind an earlier
// message whose arrival is not known.
func TestASendHandedOverAgainWhoseHandoffRecordDispatchRefusesHoldsNoLaterSend(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	receipts := r.handoffReceipts("receipts")
	send := func(script string) map[string]any {
		line := handoffRecorded("send", dispatchUUID, script)
		line["rehand_uuid"] = true
		return line
	}
	inbox := r.dialInbox()
	inbox.writeLine(send("script queued,started,init,result:self:0:pc,cancelled"))
	receipts.handoffLine("send", dispatchUUID)
	receipts.writeLine(map[string]string{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": "handoff"})
	switch got := inbox.lineFor("the answer of send"); {
	case got.ID == "send" && !got.OK && got.Error == errNotTaken.Error():
	case got.ID == "send" && !got.OK && got.Code == codeUndecided:
		refused := receipts.lineFor("the refused line of send")
		for refused.Kind != JournalAckRefused || refused.ID != "send" {
			refused = receipts.lineFor("the refused line of send")
		}
	default:
		t.Fatalf("the Send got %+v, want not taken, or undecided and then its refused line; the bridge logged:\n%s", got, r.log)
	}
	inbox.writeLine(send("say the refused Send ran"))
	row := handedAgain(t, r, receipts, "send", dispatchUUID)
	receipts.handoffLine("send", dispatchUUID)
	receipts.writeLine(handoffRefusedAck("send", dispatchUUID))
	if answer := inbox.lineFor("the answer to the Send whose handoff record Dispatch refused"); !plainRefusal(answer, "send") {
		t.Fatalf("the Send whose handoff record Dispatch refused was answered %+v, want a plain refusal saying why; the bridge logged:\n%s", answer, r.log)
	}
	chain := r.dialInbox()
	chain.writeLine(marked("running", otherUUID, runningScript))
	r.takenByEchoOrRow("running")
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	chain.writeLine(gLine)
	r.logged("Envoy delivery g waits for the next step")
	clock.advance(10 * unreadBound)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return slices.Contains(attemptReasons(held.taken(), gAttempt), HeldBehindUndecided)
	}) {
		t.Fatalf("G, behind a running turn after the refused Send, was reported held behind_undecided:\n%s\nthe bridge logged:\n%s", heldCallsString(held.taken()), r.log)
	}
	r.release("run")
	r.takenOnceSynced(chain, "running")
	r.takenOnceSynced(chain, "g")
	if n := r.writes(row); n != 0 {
		t.Fatalf("Claude Code read the refused Send under row %s %d times:\n%s", row, n, claudeRead(r.recorded()))
	}
	writtenInOrder(t, r, dispatchUUID, otherUUID, gLine["uuid"].(string))
}

// A Send marked handoff_record whose handoff record Dispatch refuses for good while the bridge
// saves its frame behind input Claude Code has not decided, before that held record is durable,
// gets one answer on its line: the plain refusal, at once, and no undecided answer once the save
// lands, since the line has left the queue. The journal keeps the refusal beside the saved frame,
// so no later bridge hands that frame over (restoreHeld), and owes the refused line it carries.
// A client holds nothing of a line it got a plain refusal of, so it acknowledges that refused line
// with nothing more (receiptLine in packages/claude-envoy/src/legion-inbox.ts). A bridge that
// records no refusal there leaves the saved frame for the next bridge to hand over.
func TestARefusedHandoffRecordOfALineBeingSavedAnswersItOnceAndKeepsTheRefusal(t *testing.T) {
	b, j := identityWriter(t)
	attempt := JournalAttempt{ID: "send", UUID: dispatchUUID}
	answer := make(chan InboxAnswer, 2)
	deliverReconciled(t, b, delivery{id: "send", uuid: dispatchUUID, message: "dispatch-send", content: "words", receipts: true, handoffRecord: true, answer: answer})
	if w := b.handingOff; w == nil || w.attempt != attempt {
		t.Fatalf("the bridge asks for the handoff record of %+v, want the Send's", w)
	}
	b.handed = map[string]*handedFrame{otherUUID: {stepEnded: true, waiting: true}}
	b.holdBehind()
	if len(b.queue) != 1 || !b.queue[0].saving {
		t.Fatalf("the queue is %+v, want the Send's frame being saved behind the undecided input", b.queue)
	}
	b.handoffRefused(receiptAck{ID: "send", UUID: dispatchUUID, Of: receiptHandoffRefused})
	for b.journalFlight != nil {
		settleJournal(t, b)
	}
	select {
	case got := <-answer:
		if want := (InboxAnswer{ID: "send", Error: errHandoffRefused.Error()}); got != want {
			t.Fatalf("the Send's line was answered %+v, want the plain refusal %+v", got, want)
		}
	default:
		t.Fatal("the Send's line has no answer once its handoff record is refused")
	}
	select {
	case extra := <-answer:
		t.Fatalf("the Send's line got a second answer %+v once its saved frame was durable", extra)
	default:
	}
	owed := []JournalReceipt{{Attempt: attempt, Of: JournalAckRefused, Count: 1, Reason: errHandoffRefused.Error(), Outcome: receiptHandoffRefused}}
	if got := j.Receipts(); !reflect.DeepEqual(got, owed) {
		t.Fatalf("the journal owes %+v, want the refused line %+v beside the saved frame", got, owed)
	}
	if n := linesUnder(b, dispatchUUID); n != 0 {
		t.Fatalf("the bridge wrote the refused Send %d times", n)
	}
}
