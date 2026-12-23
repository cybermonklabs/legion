package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *rig) receiptClient(id string) *inboxClient {
	r.t.Helper()
	client := r.dialInbox()
	client.writeLine(map[string]string{"kind": "receipts", "id": id})
	return client
}

func (c *inboxClient) receipt(kind, id, uuid string, count int) receiptLine {
	c.t.Helper()
	var got receiptLine
	c.readLine(&got)
	if got.Kind != kind || got.ID != id || got.UUID != uuid || got.Count != count || (kind == "refused" && got.Error == "") {
		c.t.Fatalf("receipt = %+v, want %s of %s/%s count %d", got, kind, id, uuid, count)
	}
	return got
}

// receiptsReading is a receipts connection whose opening line lists transcript_unread, as a client
// that reads those lines opens one.
func (r *rig) receiptsReading(id string) *inboxClient {
	r.t.Helper()
	return r.receiptsReads(id, codeTranscriptUnread)
}

// receiptsReads is a receipts connection whose opening line lists reads.
func (r *rig) receiptsReads(id string, reads ...string) *inboxClient {
	r.t.Helper()
	client := r.dialInbox()
	client.writeLine(map[string]any{"kind": "receipts", "id": id, "reads": reads})
	return client
}

// receiptWait bounds a wait for a receipts line the bridge owes once a sync of the transcript or
// an append of the journal ends, which takes milliseconds here.
const receiptWait = 30 * time.Second

// receiptsOf reads c's receipts lines, each within receiptWait, until it has the line of kind of
// each delivery of ids, and acknowledges each of those, as claude-envoy does once it has saved what
// the line changes. Any other line, a refused line of one of ids among them, is passed over
// unacknowledged.
func (c *inboxClient) receiptsOf(kind string, ids ...string) map[string]receiptLine {
	c.t.Helper()
	got, err := c.readReceipts(kind, ids)
	if err != nil {
		c.t.Fatal(err)
	}
	return got
}

// readReceipts is receiptsOf, answering why where a line does not come within receiptWait.
func (c *inboxClient) readReceipts(kind string, ids []string) (map[string]receiptLine, error) {
	c.t.Helper()
	got := make(map[string]receiptLine)
	for len(got) < len(ids) {
		if err := c.conn.SetReadDeadline(time.Now().Add(receiptWait)); err != nil {
			c.t.Fatal(err)
		}
		data, err := c.answers.ReadBytes('\n')
		if err != nil {
			return got, fmt.Errorf("no %s line of %v within %v (have %+v): %q, %w", kind, ids, receiptWait, got, data, err)
		}
		var line receiptLine
		if err := json.Unmarshal(data, &line); err != nil {
			c.t.Fatalf("the receipts connection sent %q: %v", data, err)
		}
		if line.Kind != kind || !slices.Contains(ids, line.ID) {
			continue
		}
		if kind == codeTranscriptUnread && line.Error == "" {
			c.t.Fatalf("the transcript_unread line %+v says no why", line)
		}
		got[line.ID] = line
		c.writeLine(map[string]string{"kind": "ack", "id": line.ID, "uuid": line.UUID, "of": kind})
	}
	return got, nil
}

// takenOnceSynced reads the answer to the marked person's Send id on inbox as claude-envoy takes
// it: taken, where a sync covered its row by its take, or take_unrecorded, and either way then its
// settled line, which goes out once a sync covers the row (settleSynced, holdUnsynced), on a
// receipts connection of its own, which acknowledges it; it returns once that ack is durable, so
// no later receipts connection gets the line.
func (r *rig) takenOnceSynced(inbox *inboxClient, id string) {
	r.t.Helper()
	if got := inbox.answer(); got != (InboxAnswer{ID: id, OK: true}) && (got.ID != id || got.OK || got.Code != codeTakeUnrecorded) {
		r.t.Fatalf("%s got %+v, want taken or %s, and then its settled line; the bridge logged:\n%s", id, got, codeTakeUnrecorded, r.log)
	}
	r.acknowledgedOnce(JournalAckSettled, id)
}

// takenAlone reads, within 30 s, the answer to id on inbox, a line whose client takes no
// receipts: taken, with no settled line to follow, since only a receipts-taking line's take waits
// for its row's sync and is settled on the receipts connection.
func (r *rig) takenAlone(inbox *inboxClient, id string) {
	r.t.Helper()
	if got, answered := inbox.answerWithin(30 * time.Second); !answered || got.ID != id || !got.OK || got.Error != "" || got.Code != "" {
		r.t.Fatalf("%s got %+v (answered %t) within 30s, want taken; the bridge logged:\n%s", id, got, answered, r.log)
	}
}

// unreadOnceSynced reads the answer to the marked person's Send id whose row no sync can cover as
// claude-envoy takes it: transcript_unread, where the bridge knew that by its take, or
// take_unrecorded and then its transcript_unread line, on a receipts connection of its own that
// reads such lines, which acknowledges it (recordUnsynced); it returns once that ack is durable,
// with the report of the take that answer or line carries.
func (r *rig) unreadOnceSynced(inbox *inboxClient, id string) *takenReport {
	r.t.Helper()
	got := inbox.answer()
	switch {
	case got.ID == id && !got.OK && got.Code == codeTranscriptUnread:
		return got.Taken
	case got.ID == id && !got.OK && got.Code == codeTakeUnrecorded:
		return r.acknowledgedOnce(codeTranscriptUnread, id).Taken
	default:
		r.t.Fatalf("%s got %+v, want %s, or %s and then its %s line; the bridge logged:\n%s", id, got, codeTranscriptUnread, codeTakeUnrecorded, codeTranscriptUnread, r.log)
	}
	return nil
}

// acknowledgedOnce reads the line of kind of delivery id on a receipts connection of its own that
// reads every kind, acknowledges it, waits for the ack to be durable, and returns the line.
func (r *rig) acknowledgedOnce(kind, id string) receiptLine {
	r.t.Helper()
	done := fmt.Sprintf("the %s line of Envoy delivery %s is acknowledged", kind, id)
	before := strings.Count(r.log.String(), done)
	lines, err := r.receiptsReading("receipts of "+id).readReceipts(kind, []string{id})
	if err != nil {
		r.t.Fatalf("%v; the bridge logged:\n%s", err, r.log)
	}
	r.waitFor(done, func() bool { return strings.Count(r.log.String(), done) > before })
	return lines[id]
}

// failFileSyncs fails each fsync of a file of the transcript, and syncs each directory.
func failFileSyncs(file *os.File) error {
	if info, err := file.Stat(); err == nil && info.IsDir() {
		return file.Sync()
	}
	return errors.New("input/output error")
}

// The receipts opening line gets no answer of its own. Unacked settled and refused lines go out
// again on reconnect; a durable ack retires precisely that line (including a refusal's count).
func TestReceiptsReconnectResendsOnlyUnackedLines(t *testing.T) {
	for _, late := range []string{"echo", "result:self:0:pc"} {
		t.Run(late, func(t *testing.T) {
			files := &journalFiles{}
			r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID,
				"script queued,started,init,completed,result:other:1,gate:late,"+late))
			r.stepEnds()
			inbox.undecidedAnswer("send")
			first := r.receiptClient("first")
			first.noAnswer()
			r.release("late")
			kind, count := JournalAckSettled, 0
			if late != "echo" {
				kind, count = JournalAckRefused, 1
			}
			first.receipt(kind, "send", dispatchUUID, count)
			_ = first.conn.Close()
			second := r.receiptClient("second")
			second.receipt(kind, "send", dispatchUUID, count)
			acks := 0
			acknowledged := func() {
				acks++
				r.waitFor("the ack to become durable", func() bool {
					return strings.Count(r.log.String(), "line of Envoy delivery send is acknowledged") >= acks
				})
			}
			// An ack that carries the wrong refusal number must retire no other line.
			if count != 0 {
				second.writeLine(map[string]any{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": kind, "count": count + 1})
				acknowledged()
				third := r.receiptClient("wrong count acknowledged")
				third.receipt(kind, "send", dispatchUUID, count)
				_ = third.conn.Close()
			}
			files.holdSyncs(t)
			second.writeLine(map[string]any{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": kind, "count": count})
			ack := heldSync(t, files, "the ack's sync")
			before := r.receiptClient("ack not durable")
			before.receipt(kind, "send", dispatchUUID, count)
			_ = before.conn.Close()
			ack.free()
			acknowledged()
			after := r.receiptClient("acked")
			after.noAnswer()
		})
	}
}

// An undecided frame's late take reaches the receipts connection only once its undecided mark
// and then its take are durable, so a restart that loses neither can still owe the line.
func TestLateReceiptsWaitForTheUndecidedMarkerAndDecisionSyncs(t *testing.T) {
	files := &journalFiles{}
	files.holdSyncs(t)
	r := journalRig(t, files, nil, readAhead, nil, "-p", "--resume", sessionID)
	journalStarts(t, files)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,completed,result:other:1,gate:late,echo"))
	heldSync(t, files, "the handover's sync").free()
	r.stepEnds()
	marker := heldSync(t, files, "the undecided marker's sync")
	inbox.noAnswer()
	receipts := r.receiptClient("receipts")
	r.release("late")
	receipts.noAnswer()
	marker.free()
	inbox.undecidedAnswer("send")
	take := heldSync(t, files, "the late take's sync")
	receipts.noAnswer()
	take.free()
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	if r.journalHolds(JournalUndecided, dispatchUUID) == nil || r.journalHolds(JournalTake, dispatchUUID) == nil {
		t.Fatal("the settled line has no undecided and take records")
	}
}

// A marked client resubmits a frame (same id and attempt UUID) whenever it reconnects. The
// bridge answers it from what it holds and never hands the frame over a second time: joined to the
// frame Claude Code has not decided yet, taken once taken, undecided while undecided.
func TestAResubmittedFrameIsAnsweredFromWhatTheBridgeHolds(t *testing.T) {
	for _, state := range []string{"awaiting evidence", "taken", "undecided"} {
		t.Run(state, func(t *testing.T) {
			script := "script queued,started,init,gate:take,echo,completed,result:self:1"
			if state == "undecided" {
				script = "script queued,started,init,completed,result:other:1"
			}
			r := journalRig(t, &journalFiles{}, nil, readAhead, nil, "-p", "--resume", sessionID)
			line := marked("send", dispatchUUID, script)
			first := r.dialInbox()
			first.writeLine(line)
			if state == "undecided" {
				r.stepEnds()
				first.undecidedAnswer("send")
			} else {
				r.waitFor("the frame to reach Claude Code", func() bool { return r.writes(dispatchUUID) == 1 })
				if state == "taken" {
					r.release("take")
					r.stepEnds()
					r.takenOnceSynced(first, "send")
				}
			}
			_ = first.conn.Close()
			second := r.dialInbox()
			second.writeLine(line)
			switch state {
			case "awaiting evidence":
				second.noAnswer()
				r.release("take")
				r.stepEnds()
				r.takenOnceSynced(second, "send")
			case "taken":
				r.takenAlone(second, "send")
				r.quiet()
				r.receiptsReading("after the durable ack").noAnswer()
				var ack uint64
				for _, record := range r.journal() {
					if record.ID != "send" || record.UUID != dispatchUUID {
						continue
					}
					if record.Kind == JournalAck && record.Of == JournalAckSettled {
						ack = record.Seq
					}
					if ack != 0 && record.Seq > ack && (record.Kind == JournalTake || record.Kind == JournalOwed) {
						t.Fatalf("the resubmission added %+v after its settled ack at %d", record, ack)
					}
				}
			case "undecided":
				second.undecidedAnswer("send")
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the resubmission handed the frame over %d times, want once", n)
			}
		})
	}
}

// A delivery whose third refusal the journal holds is refused, given up, and never handed over
// again; its three refused lines stay owed until acknowledged, each naming the lasting drop its
// record names, and none where the record names none.
func TestAThirdJournaledRefusalGivesTheResubmittedFrameUp(t *testing.T) {
	seed, _ := earlierHandover(t, nil, []JournalRecord{
		{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 2},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 3, Drop: droppedByHook},
	}, nil)
	r := journalRig(t, &journalFiles{}, nil, readAhead, seed, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != "" || got.Error == "" {
		t.Fatalf("the third refusal got %+v, want the existing generic refusal", got)
	}
	r.quiet()
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the given-up frame was handed over %d times", n)
	}
	receipts := r.receiptClient("receipts")
	for i, want := range []string{"", "", droppedByHook} {
		if got := receipts.receipt(JournalAckRefused, "send", dispatchUUID, i+1); got.Drop != want {
			t.Fatalf("refused line %d names the drop %q, want %q", i+1, got.Drop, want)
		}
	}
}

// unreadAtTheBound writes a marked person's Send with content to a Claude Code that reports no
// lifecycle state, ends its step without its echo, fails the reads of the held transcript until
// the step's bound, and reads its transcript_unread answer, as
// TestReadsThatKeepFailingRefuseAPersonsSendTranscriptUnreadAtTheBound runs the clock.
func unreadAtTheBound(t *testing.T, files *journalFiles, extra []string, content string) (*rig, *inboxClient, string) {
	t.Helper()
	clock := &stopClock{}
	r := journalRig(t, files, clock, extra, nil, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, content))
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	r.readFails(held, 1)
	clock.raise(rereadDelay)
	r.readFails(held, 2)
	inbox.noAnswer()
	clock.raise(rereadDelay + 3*unreadBound)
	inbox.refusedAs("send", codeTranscriptUnread)
	r.waitFor("the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	return r, inbox, held
}

// lateDecisions fails the test unless the journal holds takes take records and refusals refused
// records of the Send, and the bridge wrote it to Claude Code once.
func (r *rig) lateDecisions(takes, refusals int) {
	r.t.Helper()
	if t, n := len(r.journalAll(JournalTake, dispatchUUID)), len(r.journalAll(JournalRefused, dispatchUUID)); t != takes || n != refusals {
		r.t.Fatalf("the journal holds %d takes and %d refusals of the Send, want %d and %d", t, n, takes, refusals)
	}
	if n := r.writes(dispatchUUID); n != 1 {
		r.t.Fatalf("the bridge wrote the Send to Claude Code %d times, want once:\n%s", n, r.recorded())
	}
}

// laterRead has the person's next Send end its step without its echo, which starts a read of the
// transcript where none is under way, and ends the read under way with no row of its own.
func laterRead(r *rig, inbox *inboxClient, held string) {
	r.t.Helper()
	inbox.writeLine(InboxDelivery{ID: "later", UUID: "44444444-4444-4444-8444-444444444444", Message: "dispatch-later",
		Content: "<bash-stdout>the person's next Send</bash-stdout>"})
	r.stepEnds()
	r.readSucceeds(held, "", 2)
}

// A marked person's Send answered transcript_unread stays owed until a later read finds its row:
// its take is recorded once, and the receipts connection gets one settled line.
func TestALaterReadThatFindsItsRowTakesASendAnsweredTranscriptUnread(t *testing.T) {
	r, inbox, held := unreadAtTheBound(t, &journalFiles{}, noLifecycle, "<bash-stdout>the person pasted this output</bash-stdout>")
	receipts := r.receiptClient("receipts")
	receipts.noAnswer()
	laterRead(r, inbox, held)
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	r.quiet()
	receipts.noAnswer()
	r.lateDecisions(1, 0)
}

// lateOwedBridge is a bridge with no loop whose durable journal holds a marked person's Send it
// handed over under the capture's start and then answered transcript_unread: its handover and its
// owed mark. Claude Code has reported no state of the frame yet, and no delivery of it waits in the
// bridge.
func lateOwedBridge(t *testing.T) *bridge {
	t.Helper()
	b := &bridge{log: log.New(io.Discard, "", 0), offered: map[string]struct{}{}, claimed: map[string]struct{}{}}
	j := withTestJournal(t, b)
	records, _ := earlierHandover(t, []JournalRecord{{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}},
		[]JournalRecord{{Kind: JournalOwed, ID: "send", UUID: dispatchUUID}}, nil)
	if err := j.Append(records...); err != nil {
		t.Fatal(err)
	}
	b.indexJournal(records)
	b.handed = map[string]*handedFrame{dispatchUUID: {}}
	return b
}

// Of what Claude Code shows of a Send answered transcript_unread, a UserPromptSubmit hook's drop of
// the line the bridge wrote, the transcript's removal of it or a block of it at its own turn's
// start, and its drop unrun at a stop's own cancel, a cancelled state or a cancel answered
// cancelled, are positive evidence that it never ran. At the read after a hook's drop, its refusal
// naming that drop is recorded, which owes one refused line naming it, and nothing queues it to be
// handed over again. Where the stop has its result, the withdrawal of its message and its refusal
// with the stop's words are recorded, which owes one refused line that says the stop withdrew it.
// A cancelled state with no stop's cancel, and one after a start, prove neither take nor non-take,
// so the Send stays owed and the read records nothing. A bridge that reads only a stop's cancel drop
// as a non-take of such a Send records nothing after a hook's drop; one that reads every lasting
// drop at the read refuses the Send after a cancelled state no stop asked for.
func TestAHooksDropOrAStopsCancelDropRefusesASendAnsweredTranscriptUnread(t *testing.T) {
	const reason = "withdrawn by a stop of turn turn"
	withdrawn := []JournalRecord{
		{Kind: JournalWithdrawn, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Stop: "stop-1", Reason: reason},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1, Reason: reason},
	}
	withdrawnLine := receiptLine{Kind: JournalAckRefused, ID: "send", UUID: dispatchUUID, Error: reason, Count: 1, Withdrawn: true}
	// The hook's refusal and the decision that Claude Code did not take the Send are one batch.
	hooked := []JournalRecord{
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1, Drop: droppedByHook},
		{Kind: JournalDecided, ID: "send", UUID: dispatchUUID, Outcome: JournalOutcomeNotTaken},
	}
	hookedLine := receiptLine{Kind: JournalAckRefused, ID: "send", UUID: dispatchUUID, Error: refusedReason, Count: 1, Drop: droppedByHook}
	for _, row := range []struct {
		name     string
		hook     dropSigns
		cancel   bool
		answered bool
		states   []string
		records  []JournalRecord
		line     receiptLine
	}{
		{name: "a hook's removal", hook: dropByHook, records: hooked, line: hookedLine},
		{name: "a hook's block at its turn's start", hook: dropBlockedByHook, records: hooked, line: hookedLine},
		{name: "a stop's cancel, then cancelled", cancel: true, states: []string{"cancelled"}, records: withdrawn, line: withdrawnLine},
		{name: "a stop's cancel answered cancelled", cancel: true, answered: true, records: withdrawn, line: withdrawnLine},
		{name: "cancelled with no stop's cancel", states: []string{"cancelled"}},
		{name: "a stop's cancel, then started and cancelled", cancel: true, states: []string{"started", "cancelled"}},
		{name: "started, then cancelled", states: []string{"started", "cancelled"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := lateOwedBridge(t)
			b.wrote = map[string]struct{}{dispatchUUID: {}}
			if row.cancel {
				p := &turnStop{id: "stop-1", requests: []stopRequest{{id: "stop", turn: "turn"}}, resulted: true}
				b.handed[dispatchUUID].stop, b.handed[dispatchUUID].cancel = p, "cancel-1"
				b.cancelling = map[string]cancelRequest{"cancel-1": {p: p, uuid: dispatchUUID}}
			}
			if row.answered {
				b.cancelAnswered("cancel-1", "success", json.RawMessage(`{"cancelled":true}`))
			}
			for _, state := range row.states {
				b.frameLifecycle(dispatchUUID, state)
			}
			switch row.hook {
			case dropByHook:
				// What a read keeps of the transcript's removal row before it decides the owed Sends
				// (reconciled).
				b.leftQueue(dispatchUUID, dropByHook)
			case dropBlockedByHook:
				b.resultEvidence(resultInputs{listed: true, named: []string{dispatchUUID}, blocked: true})
			}
			// The end of the next read that succeeds and finds no row of the Send.
			b.decideLate()
			recorded := len(b.journalOps) > 0 || b.journalFlight != nil
			if row.records == nil {
				if recorded {
					t.Fatalf("the bridge records %+v of a Send no evidence decided", append(b.journalOps, b.journalFlight...))
				}
				return
			}
			if !recorded {
				t.Fatalf("the bridge records nothing of the Send after %s and the read that followed; the queue holds %+v", row.name, b.queue)
			}
			settleJournal(t, b)
			records := b.journal.Records()
			tail := records[max(len(records)-len(row.records), 0):]
			for i := range tail {
				tail[i].Seq, tail[i].At = 0, time.Time{}
			}
			if !reflect.DeepEqual(tail, row.records) {
				t.Fatalf("the journal ends with %+v, want %+v", tail, row.records)
			}
			if row.hook != 0 && slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid == dispatchUUID }) {
				t.Fatalf("the refused Send waits in the queue to be handed over again: %+v", b.queue)
			}
			w := newReceiptsWatch("receipts")
			b.addReceipts(w)
			if got := testwait.Receive(t, "the refused line", w.lines); got != row.line {
				t.Fatalf("the receipts connection got %+v, want %+v", got, row.line)
			}
		})
	}
}

// A person's Send answered transcript_unread that a UserPromptSubmit hook then drops unrun, by the
// transcript's removal of its line or a block of it at its own turn's start, is refused at the
// next read the bridge's clock makes for its owed mark: the receipts connection gets one refused
// line, which names the hook's drop, the journal holds that one refusal and no take, and Claude
// Code was written the Send once. A bridge that leaves such a Send owed sends no line.
func TestAHooksDropRefusesASendAnsweredTranscriptUnreadAtTheNextRead(t *testing.T) {
	// The shape of a hook's removal in Claude Code 2.1.310's transcript, naming the Send's line.
	removal := `{"type":"queue-operation","operation":"remove","timestamp":"2026-12-13T18:46:40.512Z","sessionId":"s","commandUuid":"` +
		dispatchUUID + `","reason":"dropped_by_hook"}` + "\n"
	for _, row := range []struct {
		name, content, rows string
		block               bool
	}{
		{name: "the transcript's removal of its line", content: "dropped by a hook", rows: removal},
		{name: "a hook's block at its turn's start", content: "script init,result:both:1,gate:turn,blocked,result:self:0", block: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, clock, held := unreadAlone(t, row.content)
			receipts := r.receiptClient("receipts")
			receipts.noAnswer()
			if row.block {
				// Claude Code starts the Send's own turn only now, and the hook blocks it there.
				r.release("turn")
				r.logged("ignoring a success result outside any turn")
			}
			r.owedWait(1, readBackoff(1))
			clock.raise(unreadBound + readBackoff(1))
			r.readSucceeds(held, row.rows, 2)
			if got := receipts.receipt(JournalAckRefused, "send", dispatchUUID, 1); got.Drop != droppedByHook {
				t.Fatalf("the refused line names the drop %q, want %q", got.Drop, droppedByHook)
			}
			r.quiet()
			receipts.noAnswer()
			r.lateDecisions(0, 1)
		})
	}
}

// A Send answered transcript_unread that Claude Code dropped unrun at a stop's cancel is withdrawn
// for good: a restart from the journal that drop left hands it to no Claude Code, and answers a
// line of it offered again withdrawn. The control's journal lacks the withdrawal record, as a
// refusal alone would leave it, and the restart replays the Send under the capture's witness.
func TestARestartAfterAStopsCancelDropWritesTheSendNoMore(t *testing.T) {
	for _, row := range []struct {
		name       string
		withdrawal bool
	}{
		{name: "the drop's records", withdrawal: true},
		{name: "control: no withdrawal record"},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := lateOwedBridge(t)
			p := &turnStop{requests: []stopRequest{{id: "stop", turn: "turn"}}, resulted: true}
			b.handed[dispatchUUID].stop, b.handed[dispatchUUID].cancel = p, "cancel-1"
			b.cancelling = map[string]cancelRequest{"cancel-1": {p: p, uuid: dispatchUUID}}
			b.frameLifecycle(dispatchUUID, "cancelled")
			settleJournal(t, b)
			var seed []JournalRecord
			for _, record := range b.journal.Records() {
				if record.Kind == JournalWithdrawn && !row.withdrawal {
					continue
				}
				record.Seq, record.At = 0, time.Time{}
				seed = append(seed, record)
			}
			r := journalRig(t, &journalFiles{}, nil, readAhead, seed, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, sendScript))
			if !row.withdrawal {
				r.stepEnds()
				r.takenOnceSynced(inbox, "send")
				if n := r.writes(dispatchUUID); n != 1 {
					t.Fatalf("the control's restart handed the Send over %d times, want once as a replay", n)
				}
				return
			}
			inbox.refusedAs("send", "withdrawn")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the restart handed the withdrawn Send over %d times:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
			}
		})
	}
}

// A Send answered transcript_unread that the read after a UserPromptSubmit hook's removal of its
// line refused (decideLate) is settled: its client posts that the session never took it, and its
// person may send it again. A restart from the journal that refusal left hands it to no Claude
// Code, though the capture's witness that no model response came after its handover, and a
// restored transcript without it, would replay it on complete context loss (replayBar): the
// refusal's batch holds the decision that Claude Code did not take it, so the restart leaves it to
// its next offer. The control's journal lacks that batch, as a crash before it was durable leaves
// it, and the restart replays the Send. A bridge whose restart judges the refused Send's handover
// again hands it over once more.
func TestARestartAfterAHooksDropOfASendAnsweredTranscriptUnreadWritesTheSendNoMore(t *testing.T) {
	for _, row := range []struct {
		name    string
		refusal bool
	}{
		{name: "the drop's records", refusal: true},
		{name: "control: no refusal record"},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := lateOwedBridge(t)
			b.wrote = map[string]struct{}{dispatchUUID: {}}
			// What a read keeps of the transcript's removal row before it decides the owed Sends
			// (reconciled), and the end of that read, which finds no row of the Send.
			b.leftQueue(dispatchUUID, dropByHook)
			b.decideLate()
			settleJournal(t, b)
			var seed []JournalRecord
			for _, record := range b.journal.Records() {
				if (record.Kind == JournalRefused || record.Kind == JournalDecided) && !row.refusal {
					continue
				}
				record.Seq, record.At = 0, time.Time{}
				seed = append(seed, record)
			}
			if refused := slices.ContainsFunc(seed, func(r JournalRecord) bool { return r.Kind == JournalRefused && r.Drop == droppedByHook }); refused != row.refusal {
				t.Fatalf("the restart's journal holds the hook's refusal %t, want %t: %+v", refused, row.refusal, seed)
			}
			r := journalRig(t, &journalFiles{}, nil, readAhead, seed, "-p", "--resume", sessionID)
			if !row.refusal {
				within(t, r, "the control's restart to hand the Send over once more", func() bool { return r.writes(dispatchUUID) == 1 })
				return
			}
			within(t, r, "the restart to leave the refused Send to its next offer", func() bool {
				return r.writes(dispatchUUID) != 0 || strings.Contains(r.log.String(), "the restart leaves attempt "+dispatchUUID+" to its next offer")
			})
			if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 0 }) {
				t.Fatalf("the restart handed the refused Send over %d times:\n%s\nthe bridge logged:\n%s", r.writes(dispatchUUID), r.recorded(), r.log)
			}
		})
	}
}

// A Send answered transcript_unread that Claude Code dropped unrun at the cancel of a stop with no
// outcome yet waits for that outcome: its withdrawal is recorded provisional, with no refusal, so
// its client gets no refused line. The stop then has no result by its bound and does not take, so
// the Send is not withdrawn: a released record follows, no refusal is recorded, and its exact frame
// goes back to the queue to be handed over again. A bridge that withdraws it at the drop records its
// withdrawal and refusal at once, whatever the stop's outcome.
func TestAStopsCancelDropOfASendAnsweredTranscriptUnreadWaitsForTheStopsOutcome(t *testing.T) {
	b := lateOwedBridge(t)
	a := JournalAttempt{ID: "send", UUID: dispatchUUID}
	p := &turnStop{id: "stop-1", requests: []stopRequest{{id: "stop", turn: "turn"}}}
	b.handed[dispatchUUID].stop, b.handed[dispatchUUID].cancel = p, "cancel-1"
	b.cancelling = map[string]cancelRequest{"cancel-1": {p: p, uuid: dispatchUUID}}
	b.frameLifecycle(dispatchUUID, "cancelled")
	settleJournal(t, b)
	refused := func() bool {
		return slices.ContainsFunc(b.journal.Records(), func(r JournalRecord) bool { return r.Kind == JournalRefused && r.UUID == dispatchUUID })
	}
	records := b.journal.Records()
	if last := records[len(records)-1]; last.Kind != JournalWithdrawn || !last.Provisional || last.Stop != "stop-1" || refused() {
		t.Fatalf("before the stop's outcome the journal ends with %+v, want the Send's provisional withdrawal by that stop and no refusal", records)
	}
	b.releaseStop(p)
	settleJournal(t, b)
	records = b.journal.Records()
	if last := records[len(records)-1]; last.Kind != JournalReleased || last.DispatchMessageID != "dispatch-send" || last.Stop != "stop-1" || refused() {
		t.Fatalf("after a stop that did not take the journal ends with %+v, want the Send's release by that stop and no refusal", records)
	}
	line := b.attempts[a].handover.Line
	if !slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid == dispatchUUID && string(d.line) == string(line) }) {
		t.Fatalf("the Send's frame did not go back to the queue: %+v", b.queue)
	}
}

// A Send answered transcript_unread whose row a later read does not find stays owed, though the
// capture forwarded a model response after its hand-over: no line reaches the receipts
// connection, and no take or refusal is recorded.
func TestASendAnsweredTranscriptUnreadStaysOwedWhereALaterReadFindsNoRow(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	r, inbox, held := unreadAtTheBound(t, &journalFiles{}, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, noLifecycle...),
		"script init,model,result:both:1")
	receipts := r.receiptClient("receipts")
	laterRead(r, inbox, held)
	r.quiet()
	receipts.noAnswer()
	r.lateDecisions(0, 0)
}

// unreadAlone writes a marked person's Send with content to a Claude Code that reports no
// lifecycle state and ends its step without its echo, holds the read of the transcript that step's
// end starts until the Send's bound answers it transcript_unread, and then fails that read: no
// delivery or stop waits for another read, so only the bridge's own clock reads the transcript
// again. The clock stands at the bound.
func unreadAlone(t *testing.T, content string) (*rig, *stopClock, string) {
	t.Helper()
	clock := &stopClock{}
	r := journalRig(t, &journalFiles{}, clock, noLifecycle, nil, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, content))
	r.readSucceeds(held, "", 1)
	r.stepEnds()
	reading := r.transcriptRead(held)
	clock.raise(unreadBound)
	inbox.refusedAs("send", codeTranscriptUnread)
	r.waitFor("the owed mark", func() bool { return r.journalHolds(JournalOwed, dispatchUUID) != nil })
	r.failRead(held, reading, 1)
	return r, clock, held
}

// owedWait waits for the nth wait the bridge sets before it reads the transcript again for an owed
// mark (rereadOwed), and fails the test unless that wait is want. The bridge sets it from the
// clock's time, so a row raises the clock only once it is set: a raise before then could fire
// another timer of the rig's and move that time on.
func (r *rig) owedWait(n int, want time.Duration) {
	r.t.Helper()
	waits := func() []string {
		var waits []string
		for _, line := range strings.Split(r.log.String(), "\n") {
			if _, wait, ok := strings.Cut(line, "so the transcript is read again in "); ok {
				waits = append(waits, wait)
			}
		}
		return waits
	}
	within(r.t, r, fmt.Sprintf("wait %d before a read for an owed mark", n), func() bool { return len(waits()) >= n })
	if got := waits()[n-1]; got != want.String() {
		r.t.Fatalf("the bridge waits %s before read %d for an owed mark, want %v", got, n, want)
	}
}

// owedReadEnds waits for the nth read of the restored transcript that the bridge's clock starts for
// the owed marks a failed read at the restart left (decideOwed) to end, and fails the test unless
// it failed where failed is set and succeeded where it is not. The read runs apart from the loop,
// and the bridge sets the wait before the next one as it starts it (rereadOwed), so a row waits for
// the read's end before it makes the transcript readable and before it raises the clock past that
// wait: a read still under way could find the transcript either way, and a wait that ends while a
// read is under way starts none, so the one after it comes twice as late.
func (r *rig) owedReadEnds(n int, failed bool) {
	r.t.Helper()
	ends := func() []bool {
		var ends []bool
		for _, line := range strings.Split(r.log.String(), "\n") {
			switch {
			case strings.Contains(line, "the read of the restored transcript failed again"):
				ends = append(ends, true)
			case strings.Contains(line, "a read of the restored transcript succeeded"):
				ends = append(ends, false)
			}
		}
		return ends
	}
	within(r.t, r, fmt.Sprintf("read %d of the restored transcript for an owed mark to end", n), func() bool { return len(ends()) >= n })
	if got := ends()[n-1]; got != failed {
		r.t.Fatalf("read %d of the restored transcript for an owed mark failed %t, want %t; the bridge logged:\n%s", n, got, failed, r.log)
	}
}

// While a Send answered transcript_unread waits on its owed mark, the bridge reads the transcript
// again on its own clock, 1 s after the mark and backing off, though nothing else waits for a
// read. A read that finds its row takes it, once, with one settled line. A Send whose row no read
// finds stays owed across those reads, with no take, refusal or second hand-over: the Claude Code
// it went to still runs and may still hold it queued, so its absence proves nothing (decideLate).
func TestTheBridgeRereadsTheTranscriptForASendAnsweredTranscriptUnread(t *testing.T) {
	for _, row := range []struct {
		name    string
		content string
		found   bool
	}{
		{name: "its row", content: "<bash-stdout>the person pasted this output</bash-stdout>", found: true},
		{name: "no row", content: "dropped the person's Send"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, clock, held := unreadAlone(t, row.content)
			receipts := r.receiptClient("receipts")
			rereads := func() int {
				return strings.Count(r.log.String(), "the native transcript is read again for a Send an owed mark keeps")
			}
			at := unreadBound
			for n := 1; n <= 4; n++ {
				wait := readBackoff(n)
				at += wait
				r.owedWait(n, wait)
				clock.raise(at - time.Millisecond)
				if testwait.Holds(200*time.Millisecond, 5*time.Millisecond, func() bool { return rereads() >= n }) {
					t.Fatalf("reread %d came before its wait of %v had passed on the bridge's clock", n, wait)
				}
				clock.raise(at)
				r.readSucceeds(held, "", n+1)
				if row.found {
					receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
					break
				}
			}
			r.quiet()
			receipts.noAnswer()
			if row.found {
				r.lateDecisions(1, 0)
				return
			}
			r.lateDecisions(0, 0)
			if r.journalHolds(JournalOwed, dispatchUUID) == nil {
				t.Fatal("the Send's owed mark is gone")
			}
		})
	}
}

// A marked person's Send answered transcript_unread, whose bridge then ended, is handed over once
// more by the restart under the capture's witness, and the replay's take sends the receipts
// connection one settled line.
func TestAReplayOfASendAnsweredTranscriptUnreadSendsOneSettledLine(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	first, _, _ := unreadAtTheBound(t, &journalFiles{}, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, noLifecycle...),
		"script init,row,result:both:1,gate:never")
	second := first.restartedWith(nil)
	receipts := second.receiptClient("receipts")
	second.stepEnds()
	second.waitFor("the replay's take", func() bool { return second.journalHolds(JournalTake, dispatchUUID) != nil })
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	second.quiet()
	receipts.noAnswer()
	if n := second.writes(dispatchUUID); n != 1 {
		t.Fatalf("the restart handed the Send over %d times, want once:\n%s\nthe bridge logged:\n%s", n, second.recorded(), second.log)
	}
}

// seenLine is the line of the marked person's Send "send" whose client recorded Claude Code's own
// row of it (InboxDelivery.RowSeen), with content where it is not "": claude-envoy writes none.
func seenLine(content string) map[string]any {
	line := marked("send", dispatchUUID, content)
	line["row_seen"] = true
	if content == "" {
		delete(line, "content")
	}
	return line
}

// A line marked row_seen after a restart is never handed to Claude Code: it is answered undecided
// at once and owed, whether the restart lost its attempt's handover record or holds it, and
// whether the reads of the transcript fail past the bound at which a Send is refused
// transcript_unread or succeed without its row. A read that then finds its row takes it once,
// which sends the receipts connection one settled line: the read of the native transcript where
// no handover is recorded, and the restart's read of the restored transcript where one is. The
// controls: a bridge that treats the marked line as new refuses the line claude-envoy writes,
// which has no content, as malformed, and answers a line with content transcript_unread at that
// bound, or hands it to Claude Code where a read finds no row of it; a bridge that answers a
// marked line taken from its handover record answers the last row taken at once.
func TestALineWhoseClientSawItsRowIsNeverHandedOver(t *testing.T) {
	for _, row := range []struct {
		name     string
		content  string
		handover bool
		readable bool
	}{
		{name: "its client's line, the handover lost and the transcript unreadable"},
		{name: "a line with content, the handover lost and the transcript unreadable", content: sendScript},
		{name: "a line with content, the handover lost and the transcript without its row", content: sendScript, readable: true},
		{name: "its client's line, the handover recorded and the transcript unreadable", handover: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var seed []JournalRecord
			if row.handover {
				seed, _ = earlierHandover(t, nil, nil, nil)
			}
			var unreadable string
			clock := &stopClock{}
			r := restartRig(t, &journalFiles{}, clock, nil, seed, func(config string) {
				if row.readable {
					return
				}
				unreadable = filepath.Join(config, "projects", unreadableProject, sessionID+".jsonl")
				if err := os.MkdirAll(unreadable, 0o700); err != nil {
					t.Fatal(err)
				}
			}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(seenLine(row.content))
			// The line is answered at once where the bridge refuses it or knows the mark, and
			// otherwise once the reads decide it; the clock is raised only once the bridge has
			// taken the line and read for it, so the bound a line waits on runs from before it.
			if row.content == "" {
				inbox.undecidedAnswer("send")
			}
			r.waitFor("the end of a read of the transcript", func() bool {
				log := r.log.String()
				return strings.Contains(log, "the read of the native transcript failed") || strings.Contains(log, "bytes of the native transcript in")
			})
			if !row.readable {
				clock.raise(unreadBound + rereadDelay)
			}
			if row.content != "" {
				inbox.undecidedAnswer("send")
			}
			r.waitFor("the line's owed mark", func() bool {
				return slices.ContainsFunc(r.journalAll(JournalOwed, dispatchUUID), func(mark JournalRecord) bool {
					return mark.DispatchMessageID == "dispatch-send" && mark.ReceiptRequired
				})
			})
			receipts := r.receiptClient("receipts")
			receipts.noAnswer()
			if unreadable != "" {
				if err := os.Remove(unreadable); err != nil {
					t.Fatal(err)
				}
			}
			r.transcriptHolds(nativeRow(dispatchUUID))
			clock.raise(3 * unreadBound)
			receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
			r.quiet()
			receipts.noAnswer()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("the bridge handed the Send over %d times:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
			}
			if takes := r.journalAll(JournalTake, dispatchUUID); len(takes) != 1 || takes[0].Evidence != JournalEvidenceRow {
				t.Fatalf("the journal holds the takes %+v, want one of its row", takes)
			}
		})
	}
}

// A line marked row_seen of an attempt an earlier bridge handed over is not answered taken from
// that handover record: while the restart's read of the transcript fails it is answered undecided
// and owed, and once a read succeeds and finds no row, the restart hands the frame over once more
// under the capture's witness of complete context loss (replayBar), whose take sends the receipts
// connection one settled line. The Send reaches Claude Code once, by that replay, and never for
// the line. The control, a bridge that answers the marked line taken from its handover record,
// answers it taken at once.
func TestALineWhoseClientSawItsRowIsAnsweredAsTheRestartsReplay(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	seed, _ := earlierHandover(t, []JournalRecord{start}, nil, nil)
	var unreadable string
	clock := &stopClock{}
	r := restartRig(t, &journalFiles{}, clock, readAhead, seed, func(config string) {
		unreadable = filepath.Join(config, "projects", unreadableProject, sessionID+".jsonl")
		if err := os.MkdirAll(unreadable, 0o700); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(seenLine(""))
	inbox.undecidedAnswer("send")
	r.waitFor("the line's owed mark", func() bool {
		return slices.ContainsFunc(r.journalAll(JournalOwed, dispatchUUID), func(mark JournalRecord) bool {
			return mark.DispatchMessageID == "dispatch-send" && mark.ReceiptRequired
		})
	})
	receipts := r.receiptClient("receipts")
	receipts.noAnswer()
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("the bridge wrote the Send to Claude Code %d times while its restart's read failed:\n%s", n, r.recorded())
	}
	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}
	clock.raise(rereadDelay)
	r.stepEnds()
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	r.quiet()
	receipts.noAnswer()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the Send to Claude Code %d times, want once, by the replay:\n%s\nthe bridge logged:\n%s", n, r.recorded(), r.log)
	}
	if !strings.Contains(r.log.String(), "the restart hands attempt "+dispatchUUID+" over once more") {
		t.Fatalf("the restart did not replay the frame; the bridge logged:\n%s", r.log)
	}
}

// A take's settled line goes out only once a sync of the transcript covers the take's row: where
// the fsync of that row fails, no settled line reaches the client. A receipts connection whose
// opening line lists transcript_unread gets exactly one transcript_unread line in its place, which
// carries the report row_unsaved since the Send's echo proves the take, and with which its client
// posts the taken receipt, and its ack retires that line; an older client's connection gets no
// line at all. The journal holds the take as unsynced, and a later receipts connection has the
// transcript read no more for it, since no read can help that row. A bridge with no
// transcript_unread line sends neither connection anything.
func TestNoSettledLineReportsATakeWhoseRowsSyncFailed(t *testing.T) {
	files, loss := &journalFiles{}, &powerLoss{failFirst: 1}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript = files.open, loss.sync
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,completed,result:other:1,gate:late,row,echo"))
	r.stepEnds()
	inbox.undecidedAnswer("send")
	reading, older := r.receiptsReading("reading"), r.receiptClient("older")
	reading.noAnswer()
	r.release("late")
	r.waitFor("the late take", func() bool { return r.journalHolds(JournalTake, dispatchUUID) != nil })
	r.logged("the native transcript could not be synced at")
	line := reading.receiptsOf(codeTranscriptUnread, "send")["send"]
	if line.UUID != dispatchUUID || !strings.Contains(line.Error, "no sync of the transcript can cover its row") {
		t.Fatalf("the transcript_unread line is %+v, want one of the Send's attempt that says why", line)
	}
	if take := r.journalHolds(JournalTake, dispatchUUID); take.Evidence != JournalEvidenceEcho && take.Evidence != JournalEvidenceResult {
		t.Fatalf("the late take rests on %q, want the Send's echo or result: %+v", take.Evidence, take)
	}
	if line.Taken == nil || !reflect.DeepEqual(*line.Taken, takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the transcript_unread line of a take its echo proves carries the report %+v, want row_unsaved alone", line.Taken)
	}
	r.logged("the transcript_unread line of Envoy delivery send is acknowledged")
	reading.noAnswer()
	older.noAnswer()
	if r.journalHolds(JournalUnsynced, dispatchUUID) == nil {
		t.Fatalf("the journal holds no unsynced record of the take: %+v", r.journal())
	}
	reads := strings.Count(r.log.String(), "bytes of the native transcript in")
	r.receiptsReading("after the ack").noAnswer()
	if n := strings.Count(r.log.String(), "bytes of the native transcript in") - reads; n != 0 {
		t.Fatalf("a receipts connection had the transcript read %d times for a take whose row no sync can cover; the bridge logged:\n%s", n, r.log)
	}
}

// A person's Send whose client takes receipts is answered taken only once a sync of the transcript
// covers its row: where the bridge's fsync of that row fails, the Send is answered
// transcript_unread though the journal holds its take, or, where the failure comes after the take,
// take_unrecorded and then a transcript_unread line. The Send's echo proves the take, so the answer
// or line carries the report row_unsaved, which its client posts as the taken receipt.
func TestASendWhoseRowsSyncFailsIsAnsweredTranscriptUnread(t *testing.T) {
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.syncTranscript = failFileSyncs }, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	taken := r.unreadOnceSynced(inbox, "send")
	take := r.journalHolds(JournalTake, dispatchUUID)
	if take == nil {
		t.Fatal("the journal holds no take of the Send")
	}
	if take.Evidence != JournalEvidenceEcho && take.Evidence != JournalEvidenceResult {
		t.Fatalf("the take rests on %q, want the Send's echo or result: %+v", take.Evidence, take)
	}
	if taken == nil || !reflect.DeepEqual(*taken, takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the cannot-tell answer of a take its %s proves carries the report %+v, want row_unsaved alone; the bridge logged:\n%s", take.Evidence, taken, r.log)
	}
}

// A line marked row_seen of a Send whose take the journal holds and whose row no sync can cover,
// its fsync having failed, is answered transcript_unread at once and never handed over, carrying
// the report row_unsaved since the Send's echo proves the take, so its client posts that report as
// the taken receipt. A bridge without this rule answers it undecided and owes it a settled line
// that never goes out.
func TestALineWhoseClientSawARowNoSyncCoversIsAnsweredTranscriptUnread(t *testing.T) {
	r := startRigWith(t, readAhead, nil, func(cfg *Config) { cfg.syncTranscript = failFileSyncs }, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	r.unreadOnceSynced(inbox, "send")
	r.stepEnds()
	r.logged("the native transcript could not be synced at")
	seen := r.dialInbox()
	seen.writeLine(seenLine(""))
	var answer InboxAnswer
	seen.readLine(&answer)
	if answer.ID != "send" || answer.OK || answer.Code != codeTranscriptUnread || answer.Error == "" || answer.Taken == nil || !reflect.DeepEqual(*answer.Taken, takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the row_seen line's answer is %+v (report %+v), want transcript_unread with a reason and the report row_unsaved alone: the Send's echo proves its take", answer, answer.Taken)
	}
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("Claude Code read %d frames of the Send, want 1:\n%s", n, r.recorded())
	}
}

// takenWhileSyncHeld runs a bridge whose fsyncs of the transcript's files wait for the returned
// func and then fail, with a receipts connection that reads transcript_unread lines, and has the
// marked person's Send "send" taken on its row while its model answer stalls: answered
// take_unrecorded, its step open.
func takenWhileSyncHeld(t *testing.T) (r *rig, clock *stopClock, provider *stalledProvider, receipts *inboxClient, failSyncs func()) {
	t.Helper()
	clock = &stopClock{}
	provider = newStalledProvider(t, eventMessageStart)
	held := make(chan struct{})
	failSyncs = sync.OnceFunc(func() { close(held) })
	t.Cleanup(failSyncs)
	r = seekRig(t, provider, clock, nil, func(cfg *Config) {
		cfg.syncTranscript = func(file *os.File) error {
			<-held
			return failFileSyncs(file)
		}
	})
	receipts = r.receiptsReading("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, stalledScript))
	r.logged(notJSONLogged("row-written"))
	clock.raise(rereadDelay)
	takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
	inbox.refusedAs("send", codeTakeUnrecorded)
	return r, clock, provider, receipts, failSyncs
}

// A line marked row_seen of a Send taken on its row while its model answer stalls, whose row's sync
// fails while its step is open, is answered undecided and owed, since the Send's echo can still
// prove the take; once the echo comes, the transcript_unread line its client gets carries the
// report row_unsaved. A bridge that answers that line transcript_unread as soon as the row is lost
// tells the client nothing of the take the echo proves a moment later.
func TestALineMarkedRowSeenOfATakeByRowWhoseRowIsLostWaitsForItsEcho(t *testing.T) {
	r, _, provider, receipts, failSyncs := takenWhileSyncHeld(t)
	failSyncs()
	r.logged("the native transcript could not be synced at")
	seen := r.dialInbox()
	seen.writeLine(seenLine(""))
	seen.undecidedAnswer("send")
	answerHeld(t, r)
	receipts.noAnswer()
	provider.release()
	r.stepEnds()
	if line := receipts.receiptsOf(codeTranscriptUnread, "send")["send"]; !reflect.DeepEqual(line.Taken, &takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the transcript_unread line carries the report %+v, want row_unsaved alone; the bridge logged:\n%s", line.Taken, r.log)
	}
}

// A Send taken on its row whose unread bound passes while its step is open, its row's sync held,
// is recorded unsynced, and its client gets its transcript_unread line then. Once its row's sync
// fails, the step still open and the echo yet to come, a later line of its attempt, Envoy's
// redelivery of the Send or a line marked row_seen, is answered transcript_unread at once: the
// attempt's one transcript_unread line went out already, so the later line has none of its own to
// wait for. A bridge that waits for the echo there answers the redelivery take_unrecorded and the
// row_seen line undecided, each waiting for a line that went out already.
func TestALaterLineOfATakeRecordedUnsyncedAtItsBoundIsAnsweredTranscriptUnreadOnceItsRowIsLost(t *testing.T) {
	for _, row := range []struct {
		name string
		line map[string]any
	}{
		{name: "its line again", line: marked("send", dispatchUUID, stalledScript)},
		{name: "a line marked row_seen", line: seenLine("")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, clock, provider, receipts, failSyncs := takenWhileSyncHeld(t)
			clock.raise(rereadDelay + unreadBound)
			if line := receipts.receiptsOf(codeTranscriptUnread, "send")["send"]; !strings.Contains(line.Error, fmt.Sprintf("within %v of its take", unreadBound)) {
				t.Fatalf("the transcript_unread line at the bound is %+v, want one that says no sync covered the row within it", line)
			}
			failSyncs()
			r.logged("the native transcript could not be synced at")
			later := r.dialInbox()
			later.writeLine(row.line)
			if got := later.answer(); got.ID != "send" || got.OK || got.Code != codeTranscriptUnread || !strings.Contains(got.Error, unsyncedLost) {
				t.Fatalf("the later line got %+v, want %s at once, since no sync can cover its row; the bridge logged:\n%s", got, codeTranscriptUnread, r.log)
			}
			answerHeld(t, r)
			provider.release()
			r.stepEnds()
		})
	}
}

// nextReceipt is the next line the bridge sends c, within rigWait.
func (c *inboxClient) nextReceipt() receiptLine {
	c.t.Helper()
	var line receiptLine
	c.readLine(&line)
	return line
}

// ack acknowledges the line of kind of of the Send "send", as claude-envoy does once it has saved
// what the line changes.
func (c *inboxClient) ack(of string) {
	c.t.Helper()
	c.writeLine(map[string]string{"kind": "ack", "id": "send", "uuid": dispatchUUID, "of": of})
}

// takenLine fails t unless c's next line is the taken line of the Send "send", with the report
// row_unsaved alone.
func takenLine(t *testing.T, r *rig, c *inboxClient) {
	t.Helper()
	if line := c.nextReceipt(); line.Kind != JournalAckTaken || line.ID != "send" || line.UUID != dispatchUUID || !reflect.DeepEqual(line.Taken, &takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the receipts connection got %+v with the report %+v, want the Send's taken line with the report row_unsaved alone; the bridge logged:\n%s", line, line.Taken, r.log)
	}
}

// lateTakenRig runs a bridge whose fsyncs of the transcript's files wait for the returned func and
// then succeed, and has the marked person's Send "send", run by script, taken on its row while its
// model answer stalls. Its row's sync held, its take is recorded unsynced at its unread bound, and
// its transcript_unread line goes out then with no report, since only its row proves the take, on
// taking, a receipts connection that reads transcript_unread and taken lines, which acknowledges
// it where acked, as claude-envoy does once it has posted the cannot-tell reply, and on older, one
// that reads transcript_unread lines alone, as a client that predates the taken line opens.
func lateTakenRig(t *testing.T, script string, acked bool) (r *rig, provider *stalledProvider, taking, older *inboxClient, syncs func()) {
	t.Helper()
	clock := &stopClock{}
	provider = newStalledProvider(t, eventMessageStart)
	held := make(chan struct{})
	syncs = sync.OnceFunc(func() { close(held) })
	t.Cleanup(syncs)
	r = seekRig(t, provider, clock, nil, func(cfg *Config) {
		cfg.syncTranscript = func(file *os.File) error {
			<-held
			return file.Sync()
		}
	})
	taking, older = r.receiptsReads("taking", codeTranscriptUnread, JournalAckTaken), r.receiptsReading("older")
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, script))
	r.logged(notJSONLogged("row-written"))
	clock.raise(rereadDelay)
	takenByRowWithin(t, r, dispatchUUID, "the Send's take on its row, one read gap after its start")
	inbox.refusedAs("send", codeTakeUnrecorded)
	clock.raise(rereadDelay + unreadBound)
	for _, c := range []*inboxClient{taking, older} {
		if line := c.nextReceipt(); line.Kind != codeTranscriptUnread || line.ID != "send" || line.UUID != dispatchUUID || line.Taken != nil {
			t.Fatalf("at the bound the receipts connection got %+v with the report %+v, want the Send's transcript_unread line with no report; the bridge logged:\n%s", line, line.Taken, r.log)
		}
	}
	if acked {
		taking.ack(codeTranscriptUnread)
		r.logged("the transcript_unread line of Envoy delivery send is acknowledged")
	}
	answerHeld(t, r)
	return r, provider, taking, older, syncs
}

// A take recorded unsynced at its bound, whose transcript_unread line went out with no report and
// was acknowledged, that its echo or a result naming it alone then proves gets one taken line, with
// the report row_unsaved, on the receipts connection that reads taken lines, which its client posts
// as the taken receipt over the cannot-tell reply; a connection that reads transcript_unread lines
// alone gets none. The journal holds the take on that evidence after the take on its row, and the
// line's ack retires it. A bridge that builds the report only when it sends the transcript_unread
// line sends nothing after that line, and its client never hears of the take.
func TestATakeProvedAfterItsTranscriptUnreadLineSendsOneTakenLine(t *testing.T) {
	for _, row := range []struct{ name, script, evidence string }{
		{name: "its echo", script: stalledScript, evidence: JournalEvidenceEcho},
		{name: "a result naming it alone", script: unechoedScript, evidence: JournalEvidenceResult},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, provider, taking, older, _ := lateTakenRig(t, row.script, true)
			provider.release()
			r.stepEnds()
			takenLine(t, r, taking)
			taking.noAnswer()
			older.noAnswer()
			var takes []string
			for _, take := range r.journalAll(JournalTake, dispatchUUID) {
				takes = append(takes, take.Evidence)
			}
			if want := []string{JournalEvidenceRow, row.evidence}; !slices.Equal(takes, want) {
				t.Fatalf("the journal holds the takes on %q, want %q", takes, want)
			}
			taking.ack(JournalAckTaken)
			r.logged("the taken line of Envoy delivery send is acknowledged")
			r.receiptsReads("after the ack", codeTranscriptUnread, JournalAckTaken).noAnswer()
		})
	}
}

// Once a sync covers the row of a take whose taken line went out, each receipts connection gets
// one settled line, with which its client posts the written receipt over the taken one, and no
// second report: the connection that had the taken line, one that never reads it, and one that
// opens after the sync, though the taken line is not acknowledged. The settled line's ack retires
// both. A bridge that reports the take again on the row's sync fails.
func TestARowSyncedAfterItsTakenLineGetsOneSettledLineAndNoSecondReport(t *testing.T) {
	r, provider, taking, older, syncs := lateTakenRig(t, stalledScript, true)
	provider.release()
	r.stepEnds()
	takenLine(t, r, taking)
	syncs()
	settled := func(c *inboxClient) {
		t.Helper()
		if line := c.nextReceipt(); line.Kind != JournalAckSettled || line.ID != "send" || line.UUID != dispatchUUID || line.Taken != nil {
			t.Fatalf("once a sync covered the row the receipts connection got %+v, want the Send's settled line; the bridge logged:\n%s", line, r.log)
		}
	}
	settled(taking)
	settled(older)
	// Opened once the bridge has sent the settled line, so the sync has counted the row.
	fresh := r.receiptsReads("after the sync", codeTranscriptUnread, JournalAckTaken)
	settled(fresh)
	for _, c := range []*inboxClient{taking, older, fresh} {
		c.noAnswer()
	}
	fresh.ack(JournalAckSettled)
	r.logged("the settled line of Envoy delivery send is acknowledged")
	r.receiptsReads("after the settled ack", codeTranscriptUnread, JournalAckTaken).noAnswer()
}

// A taken line its client has not acknowledged goes out again on a new receipts connection that
// reads it, as every owed line does, until its ack there. A bridge that sends it on one connection
// alone loses the report to a client whose connection ended before its ack.
func TestATakenLineGoesOutAgainOnANewConnectionUntilItsAck(t *testing.T) {
	r, provider, taking, _, _ := lateTakenRig(t, stalledScript, true)
	provider.release()
	r.stepEnds()
	takenLine(t, r, taking)
	_ = taking.conn.Close()
	again := r.receiptsReads("again", codeTranscriptUnread, JournalAckTaken)
	takenLine(t, r, again)
	again.noAnswer()
	again.ack(JournalAckTaken)
	r.logged("the taken line of Envoy delivery send is acknowledged")
	r.receiptsReads("after the ack", codeTranscriptUnread, JournalAckTaken).noAnswer()
}

// A client whose receipts connection ends before it acknowledges a late take's transcript_unread
// and taken lines gets the report of the take on its new connection before or with the
// transcript_unread line, never that line alone ahead of it: a transcript_unread line with no
// report reads as the cannot-tell, which a take its echo proves never shows. A bridge that leaves
// the report to the taken line alone has that client post the cannot-tell first.
func TestAReconnectBeforeTheAcksGetsTheReportBeforeOrWithTheTranscriptUnreadLine(t *testing.T) {
	r, provider, taking, _, _ := lateTakenRig(t, stalledScript, false)
	provider.release()
	r.stepEnds()
	takenLine(t, r, taking)
	_ = taking.conn.Close()
	again := r.receiptsReads("again", codeTranscriptUnread, JournalAckTaken)
	reported := false
	for kinds := map[string]bool{}; !kinds[codeTranscriptUnread] || !kinds[JournalAckTaken]; {
		line := again.nextReceipt()
		if line.ID != "send" || line.UUID != dispatchUUID || kinds[line.Kind] || line.Kind != codeTranscriptUnread && line.Kind != JournalAckTaken {
			t.Fatalf("the new receipts connection got %+v after %v, want the Send's transcript_unread and taken lines once each; the bridge logged:\n%s", line, kinds, r.log)
		}
		kinds[line.Kind] = true
		reported = reported || reflect.DeepEqual(line.Taken, &takenReport{Reason: takenRowUnsaved})
		if line.Kind == codeTranscriptUnread && !reported {
			t.Fatalf("the new receipts connection got the transcript_unread line %+v with the report %+v before any report of the take; the bridge logged:\n%s", line, line.Taken, r.log)
		}
	}
	again.noAnswer()
	again.ack(codeTranscriptUnread)
	again.ack(JournalAckTaken)
	r.logged("the transcript_unread line of Envoy delivery send is acknowledged")
	r.logged("the taken line of Envoy delivery send is acknowledged")
	r.receiptsReads("after the acks", codeTranscriptUnread, JournalAckTaken).noAnswer()
}

// A restart whose journal owes the taken line of a late take sends it on each receipts connection
// that reads it, after the Send's transcript_unread line, which carries the report row_unsaved too,
// until its ack; a connection that reads transcript_unread lines alone gets that report on the
// transcript_unread line and no taken line. A restart that reads no taken line from its journal
// tells such a client nothing of the take.
func TestARestartSendsTheTakenLineItsJournalOwes(t *testing.T) {
	seed := append(slices.Clone(observedSeed(t)[:2]),
		rawRecord{"kind": JournalTake, "id": "send", "uuid": dispatchUUID, "evidence": JournalEvidenceRow, "row_found": true},
		owedMarkLine,
		rawRecord{"kind": JournalUnsynced, "id": "send", "uuid": dispatchUUID, "reason": unsyncedReason},
		rawRecord{"kind": JournalTake, "id": "send", "uuid": dispatchUUID, "evidence": JournalEvidenceEcho},
		rawRecord{"kind": JournalLateTake, "id": "send", "uuid": dispatchUUID},
		rawRecord{"kind": JournalResponse, "capture_id": "capture", "request": 1, "bytes": 2, "data": []byte("{}")})
	r := lostRig(t, nil, seed, func(config string) {
		writeRestored(t, restoredTranscript(config), claudeRow(repairParent, "")+claudeRow(observedCall, dispatchUUID))
	})
	r.logged("the restart takes attempt " + dispatchUUID + ": the journal holds a take of it, and the restored transcript holds it or a turn it began")
	taking, older := r.receiptsReads("taking", codeTranscriptUnread, JournalAckTaken), r.receiptsReading("older")
	if line := taking.nextReceipt(); line.Kind != codeTranscriptUnread || line.ID != "send" || line.Error != unsyncedReason || !reflect.DeepEqual(line.Taken, &takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the receipts connection that reads taken lines got %+v with the report %+v, want the Send's transcript_unread line with the report row_unsaved; the bridge logged:\n%s", line, line.Taken, r.log)
	}
	takenLine(t, r, taking)
	if line := older.nextReceipt(); line.Kind != codeTranscriptUnread || line.ID != "send" || !reflect.DeepEqual(line.Taken, &takenReport{Reason: takenRowUnsaved}) {
		t.Fatalf("the receipts connection that reads transcript_unread lines alone got %+v with the report %+v, want the Send's transcript_unread line with the report row_unsaved; the bridge logged:\n%s", line, line.Taken, r.log)
	}
	taking.noAnswer()
	older.noAnswer()
	taking.ack(codeTranscriptUnread)
	taking.ack(JournalAckTaken)
	r.logged("the transcript_unread line of Envoy delivery send is acknowledged")
	r.logged("the taken line of Envoy delivery send is acknowledged")
	r.receiptsReads("after the acks", codeTranscriptUnread, JournalAckTaken).noAnswer()
}

// A Send answered undecided whose late take waits only for its row's sync is reported held
// awaiting_take until its settled line goes out, as one answered take_unrecorded for that wait
// is: Dispatch shows it waiting, with no held line. It goes there straight from its hold as the
// undecided input, with no none between its take and that hold, and none comes before its settled
// line. A bridge without this rule reports no hold of it while its row's fsync is held; one that
// clears its hold at the take and holds it again for the settled line has a reader that loads the
// attempt in between see it held by nothing.
func TestASendAnsweredBeforeItsTakeIsHeldAwaitingTakeUntilItsSettledLine(t *testing.T) {
	reports, files, loss := &fakeHeld{}, &journalFiles{}, &powerLoss{hold: make(chan struct{})}
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript, cfg.Held = files.open, loss.sync, reports
	}, "-p", "--resume", sessionID)
	line, attempt := guardedSend(t, "send", "dispatch-send", 1, "script queued,started,init,completed,result:other:1,gate:late,row,echo")
	inbox := r.dialInbox()
	inbox.writeLine(line)
	r.stepEnds()
	inbox.undecidedAnswer("send")
	receipts := r.receiptsReading("receipts")
	r.release("late")
	want := []HeldReason{HeldUndecidedInput, HeldAwaitingTake}
	calls := r.reported(reports, heldCall{method: "Attempt", attempt: attempt, reason: HeldAwaitingTake})
	if reasons := attemptReasons(calls, attempt); !slices.Equal(reasons, want) {
		t.Fatalf("by its late take, its row unsynced, the Send was reported %v, want %v, with no none between:\n%s", reasons, want, heldCallsString(calls))
	}
	receipts.noAnswer()
	if calls := reports.taken(); !slices.Equal(attemptReasons(calls, attempt), want) {
		t.Fatalf("the hold changed before the settled line went out:\n%s", heldCallsString(calls))
	}
	release()
	receipts.receiptsOf(JournalAckSettled, "send")
	r.reported(reports, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
}

// A marked Send whose take the journal cannot record at once is answered take_unrecorded, which
// owes it a settled line, and held record_unsaved. Once the journal records the take, its row
// still unsynced, the Send goes from that hold straight to awaiting_take, with no none between,
// though the owed mark that makes the journal owe that line is not durable yet, and none comes
// before its settled line. A bridge that clears the hold at the take and holds it again only once
// the mark is durable has a reader that loads the attempt in between see it held by nothing.
func TestASendTakenWhileTheJournalCannotRecordGoesStraightToAwaitingTakeOnceItCan(t *testing.T) {
	reports, loss := &fakeHeld{}, &powerLoss{hold: make(chan struct{})}
	files := &journalFiles{failSyncOf: `"kind":"take"`}
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript, cfg.Held = files.open, loss.sync, reports
	}, "-p", "--resume", sessionID)
	line, attempt := guardedSend(t, "send", "dispatch-send", 1, sendScript)
	uuid := line["uuid"].(string)
	inbox := r.dialInbox()
	inbox.writeLine(line)
	inbox.refusedAs("send", codeTakeUnrecorded)
	if !files.failedOnce() {
		t.Fatalf("the Send was answered %s, but no sync of its take failed; the bridge logged:\n%s", codeTakeUnrecorded, r.log)
	}
	r.reported(reports, heldCall{method: "Attempt", attempt: attempt, reason: HeldRecordUnsaved})
	receipts := r.receiptsReading("receipts")
	want := []HeldReason{HeldRecordUnsaved, HeldAwaitingTake}
	calls := r.reported(reports, heldCall{method: "Attempt", attempt: attempt, reason: HeldAwaitingTake})
	if reasons := attemptReasons(calls, attempt); !slices.Equal(reasons, want) {
		t.Fatalf("once the journal recorded its take, its row unsynced, the Send was reported %v, want %v, with no none between:\n%s", reasons, want, heldCallsString(calls))
	}
	r.waitFor("the take's owed mark", func() bool { return r.journalHolds(JournalOwed, uuid) != nil })
	receipts.noAnswer()
	if calls := reports.taken(); !slices.Equal(attemptReasons(calls, attempt), want) {
		t.Fatalf("the hold changed before the settled line went out:\n%s", heldCallsString(calls))
	}
	release()
	receipts.receiptsOf(JournalAckSettled, "send")
	r.reported(reports, heldCall{method: "Attempt", attempt: attempt, reason: HeldNone})
}

// A restart hands a marked Send's frame over once more (a replay), held record_unsaved, and the
// plugin's new line of the same attempt waits on that frame. One echo takes both in one turn. The
// replay's own delivery waits for no answer and the journal owes its attempt nothing yet, but the
// new line waits for its answer, which is take_unrecorded while no sync covers the row: the attempt
// goes from record_unsaved straight to awaiting_take, with no none between, and gets one settled
// line once a sync covers the row. A bridge that decides each delivery's hold alone reports none
// at the replay's take, and the new line's answer then holds the attempt again.
func TestAReplayAndANewLineOfOneAttemptTakenTogetherGoStraightToAwaitingTake(t *testing.T) {
	frame, err := userLine("script gate:together,queued,started,init,echo,assistant,completed,result:self:1", nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{
		{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
		{Kind: JournalHandover, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Line: frame, ReceiptRequired: true, CaptureID: "capture"},
	}
	reports, loss := &fakeHeld{}, &powerLoss{hold: make(chan struct{})}
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.syncTranscript, cfg.Held = loss.sync, reports
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	r.logged("the restart hands attempt " + dispatchUUID + " over once more")
	r.reported(reports, heldCall{method: "Message", message: "dispatch-send", reason: HeldRecordUnsaved})
	r.waitFor("Claude Code to read the replay", func() bool { return r.writes(dispatchUUID) == 1 })
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	inbox.noAnswer()
	receipts := r.receiptsReading("receipts")
	r.release("together")
	if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
		t.Fatalf("the new line got %+v before the row's sync, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
	}
	want := []HeldReason{HeldRecordUnsaved, HeldAwaitingTake}
	if calls := reports.taken(); !slices.Equal(messageReasons(calls, "dispatch-send"), want) {
		t.Fatalf("by the new line's answer, the row unsynced, the attempt was reported %v, want %v, with no none between:\n%s", messageReasons(calls, "dispatch-send"), want, heldCallsString(calls))
	}
	receipts.noAnswer()
	if calls := reports.taken(); !slices.Equal(messageReasons(calls, "dispatch-send"), want) {
		t.Fatalf("the hold changed before the settled line went out:\n%s", heldCallsString(calls))
	}
	release()
	receipts.receiptsOf(JournalAckSettled, "send")
	receipts.noAnswer()
	r.waitFor("the hold cleared once the settled line went out", func() bool {
		return slices.Equal(messageReasons(reports.taken(), "dispatch-send"), []HeldReason{HeldRecordUnsaved, HeldAwaitingTake, HeldNone})
	})
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("Claude Code read the frame %d times, want once:\n%s", n, r.recorded())
	}
}

// A restart decides taken a marked Send's attempt an earlier bridge handed over, whose row the
// restored transcript holds, and holds it record_unsaved until that decision is durable; a new line
// of the attempt that comes before then waits for the decision. Once it is durable, the restart's
// own delivery waits for no answer and the journal owes its attempt nothing, but the waiting line
// waits for its answer, which is take_unrecorded while no sync covers the row: the attempt goes
// from record_unsaved straight to awaiting_take, with no none between, until its settled line. A
// bridge that clears the restart's hold before it answers the waiting line reports none, and the
// line's answer then holds the attempt again.
func TestARestartsDecidedTakeWithALineWaitingForItsAnswerGoesStraightToAwaitingTake(t *testing.T) {
	frame, err := userLine(sendScript, nil, dispatchUUID)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{{Kind: JournalHandover, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", Line: frame, ReceiptRequired: true}}
	reports, files, loss := &fakeHeld{}, &journalFiles{}, &powerLoss{hold: make(chan struct{})}
	files.holdSyncs(t)
	release := sync.OnceFunc(func() { close(loss.hold) })
	t.Cleanup(release)
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript, cfg.Held = files.open, loss.sync, reports
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
		seedJournal(t, *cfg, seed)
	}, "-p", "--resume", sessionID)
	// Registered after the rig's cleanup, so it runs first: the bridge's end waits on no held sync.
	t.Cleanup(func() { freeHeldSyncs(files) })
	heldSyncOf(t, r, files, JournalDecided, dispatchUUID)
	r.reported(reports, heldCall{method: "Message", message: "dispatch-send", reason: HeldRecordUnsaved})
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	inbox.noAnswer()
	freeHeldSyncs(files)
	if got := inbox.answer(); got.ID != "send" || got.OK || got.Code != codeTakeUnrecorded {
		t.Fatalf("the waiting line got %+v before the row's sync, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
	}
	want := []HeldReason{HeldRecordUnsaved, HeldAwaitingTake}
	if calls := reports.taken(); !slices.Equal(messageReasons(calls, "dispatch-send"), want) {
		t.Fatalf("by the waiting line's answer, the row unsynced, the attempt was reported %v, want %v, with no none between:\n%s", messageReasons(calls, "dispatch-send"), want, heldCallsString(calls))
	}
	release()
	r.acknowledgedOnce(JournalAckSettled, "send")
	r.waitFor("the hold cleared once the settled line went out", func() bool {
		return slices.Equal(messageReasons(reports.taken(), "dispatch-send"), []HeldReason{HeldRecordUnsaved, HeldAwaitingTake, HeldNone})
	})
	if n := r.writes(dispatchUUID); n != 0 {
		t.Fatalf("Claude Code read the decided frame %d times, want never:\n%s", n, r.recorded())
	}
}

// A take of a person's Send that waits for its answer counts among its attempt's answering takes
// (bridge.answering) until answerSynced has given that answer, or, where the journal could not
// record the take at once, until the owed mark of its take_unrecorded answer is durable, and no
// longer. A count left standing would let a later delivery of the attempt hold it awaiting_take
// once nothing owes a settled line that could end that hold.
func TestATakesAnsweringCountEndsWithItsAnswer(t *testing.T) {
	for _, outage := range []bool{false, true} {
		t.Run(map[bool]string{false: "recorded at once", true: "recorded once the journal records again"}[outage], func(t *testing.T) {
			files := &journalFiles{}
			if outage {
				files.failSyncOf = `"kind":"take"`
			}
			j, err := OpenJournal(context.Background(), JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), openFile: files.open})
			if err != nil {
				t.Fatal(err)
			}
			stop := make(chan struct{})
			t.Cleanup(func() {
				close(stop)
				_ = j.Close()
			})
			// A read under way, so the answer's wish for a read of the transcript starts none here.
			b := &bridge{log: log.New(io.Discard, "", 0), reading: make(chan nativeSnapshot)}
			b.journal, b.journalDone, b.stop, b.recovered, b.restoredLoaded = j, make(chan error), stop, true, true
			answer := make(chan InboxAnswer, 1)
			d := delivery{id: "send", uuid: dispatchUUID, message: "dispatch-send", receipts: true, answer: answer}
			a := JournalAttempt{ID: d.id, UUID: d.uuid}
			b.answerTaken(d, JournalEvidenceEcho)
			if n := b.answering[a]; n != 1 {
				t.Fatalf("the take began with its attempt counted %d times, want once", n)
			}
			settleJournal(t, b)
			if outage {
				if got := testwait.Receive(t, "the take's answer", answer); got.ID != "send" || got.Code != codeTakeUnrecorded {
					t.Fatalf("the take was answered %+v while the journal could not record it, want %s", got, codeTakeUnrecorded)
				}
				if n := b.answering[a]; n != 1 {
					t.Fatalf("while its record waited for the journal the attempt was counted %d times, want once", n)
				}
				b.journalRetry, b.journalDown = nil, false
				b.pumpJournal()
				settleJournal(t, b)
				if n := b.answering[a]; n != 1 {
					t.Fatalf("before its owed mark was durable the attempt was counted %d times, want once", n)
				}
				settleJournal(t, b)
			}
			if n, counted := b.answering[a]; counted {
				t.Fatalf("once the take's answer path ended its attempt was still counted %d times", n)
			}
		})
	}
}

// A restart clears any hold an earlier bridge reported of a Send marked row_seen whose take the
// journal holds with no handover of it (oweSeen), as it clears a handed-over Send's whose take it
// holds: awaiting_take while its settled line waited for its row's sync among them. A bridge
// without this rule reports nothing of it.
func TestARestartClearsTheHoldOfATakenRowSeenSendWithNoHandover(t *testing.T) {
	reports := &fakeHeld{}
	seed := []JournalRecord{
		{Kind: JournalOwed, ID: "send", UUID: dispatchUUID, DispatchMessageID: "dispatch-send", ReceiptRequired: true},
		{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceRow, RowFound: true},
	}
	r := heldRig(t, reports, &journalFiles{}, nil, seed, func(config string) {
		writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
	})
	r.reported(reports, heldCall{method: "Message", message: "dispatch-send", reason: HeldNone})
}

// A settled ack outlives its client's process: the client saves a retry of the write receipt
// before it acks, so a redelivery after a restart needs no second settled line, even while the
// restored row's sync waits.
func TestASendTakenBeforeARestartOwesNoSecondSettledLineAfterItsDurableAck(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	released, _ := legacyHandover(t, dispatchUUID, legacyRowWords)
	send := map[string]any{"id": "redelivered", "uuid": exactUUID, "legacy_uuid": dispatchUUID, "message": dispatchUUID,
		"content": legacyRowWords, "take_receipts": true}
	held := func() (func(*os.File) error, func()) {
		loss := &powerLoss{hold: make(chan struct{})}
		release := sync.OnceFunc(func() { close(loss.hold) })
		t.Cleanup(release)
		return loss.sync, release
	}
	unrecordedThenSettled := func(r *rig, release func()) {
		r.t.Helper()
		inbox := r.dialInbox()
		inbox.writeLine(send)
		if got := inbox.answer(); got.ID != "redelivered" || got.OK || got.Code != codeTakeUnrecorded {
			r.t.Fatalf("before the row's sync the Send got %+v, want %s; the bridge logged:\n%s", got, codeTakeUnrecorded, r.log)
		}
		release()
		r.acknowledgedOnce(JournalAckSettled, "redelivered")
	}
	fsync, release := held()
	first := relaunchedRig(t, []JournalRecord{start, released}, nativeRow(dispatchUUID), fsync)
	unrecordedThenSettled(first, release)
	first.end()
	journal, err := os.ReadFile(claudelaunch.JournalPath(filepath.Dir(first.record), sessionID))
	if err != nil {
		t.Fatal(err)
	}
	fsync, release = held()
	files := &journalFiles{}
	second := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript = files.open, fsync
		writeRestored(t, filepath.Join(envValue(cfg.Env, "CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
		path, err := cfg.JournalPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, journal, 0o600); err != nil {
			t.Fatal(err)
		}
	}, "-p", "--resume", sessionID)
	t.Cleanup(func() { freeHeldSyncs(files) })
	t.Cleanup(release)
	inbox := second.dialInbox()
	inbox.writeLine(send)
	second.takenAlone(inbox, "redelivered")
	second.quiet()
	second.receiptsReading("after the restart").noAnswer()
	var ack uint64
	for _, record := range second.journal() {
		if record.ID != "redelivered" || record.UUID != exactUUID {
			continue
		}
		if record.Kind == JournalAck && record.Of == JournalAckSettled {
			ack = record.Seq
		}
		if ack != 0 && record.Seq > ack && record.Kind == JournalOwed {
			t.Fatalf("the restart added %+v after the settled ack at %d", record, ack)
		}
	}
}

// A marked person's Send whose row a sync already covers when its take is answered is answered
// taken, and its settled line follows on a receipts connection all the same, as for a Send held
// for that sync: its client posts the write receipt at that line or beside the Send's own row, and
// Claude Code reports that row only over the client's mod link, which may be down. The answer
// waits for the owed mark that makes the journal owe the line, so a later bridge owes it too, and
// the client's ack retires it. An unmarked line taken so gets its taken answer alone, with no owed
// mark. A bridge without this rule answers the marked Send taken at once and sends no settled line.
func TestASendTakenOnARowASyncCoversGetsItsSettledLine(t *testing.T) {
	start := JournalRecord{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion}
	take := JournalRecord{Kind: JournalTake, ID: "send", UUID: dispatchUUID, Evidence: JournalEvidenceEcho}
	for _, marked := range []bool{true, false} {
		t.Run(fmt.Sprintf("marked %t", marked), func(t *testing.T) {
			seed, _ := earlierHandover(t, []JournalRecord{start}, []JournalRecord{take}, func(h *JournalRecord) { h.ReceiptRequired = marked })
			files := &journalFiles{}
			r := restartRig(t, files, nil, readAhead, seed, func(config string) {
				writeRestored(t, filepath.Join(config, "projects", "project", sessionID+".jsonl"), nativeRow(dispatchUUID))
			}, "-p", "--resume", sessionID)
			rowFoundOnceSynced(t, r, true)
			line := map[string]any{"id": "send", "uuid": dispatchUUID, "message": "dispatch-send", "content": sendScript}
			inbox := r.dialInbox()
			if marked {
				line["take_receipts"] = true
				files.holdSyncs(t)
				inbox.writeLine(line)
				if got, answered := inbox.answerWithin(300 * time.Millisecond); answered {
					t.Fatalf("the Send got %+v while every journal sync was held, before any owed mark that owes its settled line was durable; the bridge logged:\n%s", got, r.log)
				}
				freeHeldSyncs(files)
			} else {
				inbox.writeLine(line)
			}
			if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("the Send got %+v, want taken; the bridge logged:\n%s", got, r.log)
			}
			mark := r.journalHolds(JournalOwed, dispatchUUID)
			switch {
			case marked && (mark == nil || mark.DispatchMessageID != "dispatch-send" || !mark.ReceiptRequired):
				t.Fatalf("the journal holds the owed mark %+v, want one that owes the Send's settled line", mark)
			case marked:
				r.acknowledgedOnce(JournalAckSettled, "send")
			case mark != nil:
				t.Fatalf("the unmarked line's take recorded %s: %+v", JournalOwed, mark)
			}
			r.receiptsReading("after the answer").noAnswer()
			if n := r.writes(dispatchUUID); n != 0 {
				t.Fatalf("Claude Code read %d frames of the Send, want none:\n%s", n, r.recorded())
			}
		})
	}
}

// An older plugin's line that an earlier bridge handed over again under a row id of its own, R,
// and that bridge died before any model answer, so the restart replays the line under R. A hook
// then drops the replay for good, and the line goes to Claude Code again: under a new row, since
// Claude Code skips a line of a uuid it read. A bridge that asks only whether it wrote the line's
// own uuid writes R a second time, which Claude Code answers with its echo alone, so the Send never
// runs.
func TestALineReplayedUnderItsRowGoesAgainUnderANewRowAfterALastingDrop(t *testing.T) {
	const message, row = "dispatch-f", "5e5e5e5e-5e5e-4e5e-8e5e-5e5e5e5e5e5e"
	line, err := userLine("cancelscript once,queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1", nil, row)
	if err != nil {
		t.Fatal(err)
	}
	seed := []JournalRecord{
		{Kind: JournalCaptureStart, CaptureID: "capture", ClaudeVersion: fakeClaudeVersion},
		{Kind: JournalHandover, ID: message, UUID: heldTag(message), DispatchMessageID: message, RowUUID: row, Line: line, CaptureID: "capture"},
	}
	r := restartRig(t, &journalFiles{}, nil, readAhead, seed, nil, "-p", "--resume", sessionID)
	within(t, r, "the replay under R", func() bool { return r.writes(row) == 1 })
	again := unannouncedRow(t, r, message)
	if again == row {
		t.Fatalf("the line went again under its replayed row %s; the bridge logged:\n%s", row, r.log)
	}
	within(t, r, "the line under its new row", func() bool { return r.writes(again) == 1 })
	if n := r.writes(row); n != 1 {
		t.Fatalf("Claude Code read row %s %d times, want once:\n%s", row, n, claudeRead(r.recorded()))
	}
}
