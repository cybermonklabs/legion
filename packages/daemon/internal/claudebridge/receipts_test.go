package claudebridge

import (
	"encoding/json"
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
	"testing"
	"time"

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

// B: an undecided frame's late take reaches the receipts connection only once its undecided mark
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

// B: a marked client resubmits a frame (same id and attempt UUID) whenever it reconnects. The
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
					if got := first.answer(); !got.OK {
						t.Fatalf("first answer = %+v, want taken", got)
					}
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
				if got := second.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
					t.Fatalf("resubmission = %+v, want the held frame's take", got)
				}
			case "taken":
				if got := second.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
					t.Fatalf("resubmission = %+v, want taken", got)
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

// B: a delivery whose third refusal the journal holds is refused, given up, and never handed over
// again; its three refused lines stay owed until acknowledged.
func TestAThirdJournaledRefusalGivesTheResubmittedFrameUp(t *testing.T) {
	seed, _ := earlierHandover(t, nil, []JournalRecord{
		{Kind: JournalUndecided, ID: "send", UUID: dispatchUUID},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 2},
		{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 3},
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
	for count := 1; count <= 3; count++ {
		receipts.receipt(JournalAckRefused, "send", dispatchUUID, count)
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

// Of the lifecycle states Claude Code reports of a Send answered transcript_unread, only its drop
// of the frame unrun at a stop's own cancel, a cancelled state or a cancel answered cancelled, is
// positive evidence that it never ran: the withdrawal of its message and its refusal with the
// stop's words are recorded, which owes one refused line that says the stop withdrew it. A
// cancelled state with no stop's cancel, and one after a start, prove neither take nor non-take,
// so the Send stays owed and nothing is recorded.
func TestOnlyAStopsCancelDropRefusesASendAnsweredTranscriptUnread(t *testing.T) {
	for _, row := range []struct {
		name     string
		cancel   bool
		answered bool
		states   []string
		refused  bool
	}{
		{name: "a stop's cancel, then cancelled", cancel: true, states: []string{"cancelled"}, refused: true},
		{name: "a stop's cancel answered cancelled", cancel: true, answered: true, refused: true},
		{name: "cancelled with no stop's cancel", states: []string{"cancelled"}},
		{name: "a stop's cancel, then started and cancelled", cancel: true, states: []string{"started", "cancelled"}},
		{name: "started, then cancelled", states: []string{"started", "cancelled"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			b := lateOwedBridge(t)
			if row.cancel {
				p := &turnStop{requests: []stopRequest{{id: "stop", turn: "turn"}}}
				b.handed[dispatchUUID].stop, b.handed[dispatchUUID].cancel = p, "cancel-1"
				b.cancelling = map[string]cancelRequest{"cancel-1": {p: p, uuid: dispatchUUID}}
			}
			if row.answered {
				b.cancelAnswered("cancel-1", "success", json.RawMessage(`{"cancelled":true}`))
			}
			for _, state := range row.states {
				b.frameLifecycle(dispatchUUID, state)
			}
			if !row.refused {
				if len(b.journalOps) > 0 || b.journalFlight != nil {
					t.Fatalf("the bridge records %+v of a Send no evidence decided", append(b.journalOps, b.journalFlight...))
				}
				return
			}
			settleJournal(t, b)
			const reason = "withdrawn by a stop of turn turn"
			records := b.journal.Records()
			tail := records[max(len(records)-2, 0):]
			wantTail := []JournalRecord{
				{Kind: JournalWithdrawn, ID: "send", UUID: dispatchUUID, Message: "dispatch-send", Reason: reason},
				{Kind: JournalRefused, ID: "send", UUID: dispatchUUID, Count: 1, Reason: reason},
			}
			for i := range tail {
				tail[i].Seq, tail[i].At = 0, time.Time{}
			}
			if !reflect.DeepEqual(tail, wantTail) {
				t.Fatalf("the journal ends with %+v, want %+v", tail, wantTail)
			}
			w := newReceiptsWatch("receipts")
			b.addReceipts(w)
			want := receiptLine{Kind: JournalAckRefused, ID: "send", UUID: dispatchUUID, Error: reason, Count: 1, Withdrawn: true}
			if got := testwait.Receive(t, "the refused line", w.lines); got != want {
				t.Fatalf("the receipts connection got %+v, want %+v", got, want)
			}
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
			p := &turnStop{requests: []stopRequest{{id: "stop", turn: "turn"}}}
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
				if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
					t.Fatalf("the control's resubmission got %+v, want taken as a replay; the bridge logged:\n%s", got, r.log)
				}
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
	r.waitFor(fmt.Sprintf("wait %d before a read for an owed mark", n), func() bool { return len(waits()) >= n })
	if got := waits()[n-1]; got != want.String() {
		r.t.Fatalf("the bridge waits %s before read %d for an owed mark, want %v", got, n, want)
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
					return mark.Message == "dispatch-send" && mark.ReceiptRequired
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
// under the capture's witness (C1), whose take sends the receipts connection one settled line. The
// Send reaches Claude Code once, by that replay, and never for the line. The control, a bridge
// that answers the marked line taken from its handover record, answers it taken at once.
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
			return mark.Message == "dispatch-send" && mark.ReceiptRequired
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
// the fsync of that row fails, the journal holds the take but no settled line reaches the client,
// which holds the Send.
func TestNoSettledLineReportsATakeWhoseRowsSyncFailed(t *testing.T) {
	files, loss := &journalFiles{}, &powerLoss{failFirst: 1}
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.journalFile, cfg.syncTranscript = files.open, loss.sync
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,completed,result:other:1,gate:late,row,echo"))
	r.stepEnds()
	inbox.undecidedAnswer("send")
	receipts := r.receiptClient("receipts")
	receipts.noAnswer()
	r.release("late")
	r.waitFor("the late take", func() bool { return r.journalHolds(JournalTake, dispatchUUID) != nil })
	receipts.noAnswer()
	r.logged("the native transcript could not be synced at")
	receipts.noAnswer()
}

// A person's Send whose client takes receipts is answered taken only once a sync of the transcript
// covers its row: where the bridge's fsync of that row fails, the Send is answered
// transcript_unread though the journal holds its take, so its client posts the cannot-tell reply.
func TestASendWhoseRowsSyncFailsIsAnsweredTranscriptUnread(t *testing.T) {
	r := startRigWith(t, readAhead, nil, func(cfg *Config) {
		cfg.syncTranscript = func(file *os.File) error {
			if info, err := file.Stat(); err == nil && info.IsDir() {
				return file.Sync()
			}
			return fmt.Errorf("input/output error")
		}
	}, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, sendScript))
	var got InboxAnswer
	inbox.readLine(&got)
	if got.ID != "send" || got.OK || got.Code != codeTranscriptUnread {
		t.Fatalf("the Send whose row's fsync failed got %+v, want %s", got, codeTranscriptUnread)
	}
	if r.journalHolds(JournalTake, dispatchUUID) == nil {
		t.Fatal("the journal holds no take of the Send")
	}
}
