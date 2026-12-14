package claudebridge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

// A marked person's Send answered transcript_unread stays owed: the first read that started after
// its step's end and succeeds decides it, the one the last failed read's retry started or else
// the one the person's next Send starts. Where Claude Code wrote its row, its take is recorded
// once and the receipts connection gets one settled line; where it did not, one refused line.
// Claude Code is written the Send once.
func TestALaterReadDecidesASendAnsweredTranscriptUnreadOnTheReceiptsConnection(t *testing.T) {
	const laterUUID = "44444444-4444-4444-8444-444444444444"
	for _, row := range []struct {
		name, content, kind string
		count               int
	}{
		{name: "its row", content: "<bash-stdout>the person pasted this output</bash-stdout>", kind: JournalAckSettled},
		{name: "no row", content: "dropped say never taken", kind: JournalAckRefused, count: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, inbox, held := unreadAtTheBound(t, &journalFiles{}, noLifecycle, row.content)
			receipts := r.receiptClient("receipts")
			receipts.noAnswer()
			inbox.writeLine(InboxDelivery{ID: "later", UUID: laterUUID, Message: "dispatch-later", Content: "<bash-stdout>the person's next Send</bash-stdout>"})
			r.stepEnds()
			r.readSucceeds(held, "", 2)
			receipts.receipt(row.kind, "send", dispatchUUID, row.count)
			r.quiet()
			receipts.noAnswer()
			takes, refusals := len(r.journalAll(JournalTake, dispatchUUID)), len(r.journalAll(JournalRefused, dispatchUUID))
			if want := map[string][2]int{JournalAckSettled: {1, 0}, JournalAckRefused: {0, 1}}[row.kind]; takes != want[0] || refusals != want[1] {
				t.Fatalf("the journal holds %d takes and %d refusals of the Send, want %v", takes, refusals, want)
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the Send to Claude Code %d times, want once:\n%s", n, r.recorded())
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
		"script init,row,result:other:1,gate:never")
	second := first.restartedWith(nil)
	receipts := second.receiptClient("receipts")
	second.stepEnds()
	receipts.receipt(JournalAckSettled, "send", dispatchUUID, 0)
	second.quiet()
	receipts.noAnswer()
	if n := second.writes(dispatchUUID); n != 1 {
		t.Fatalf("the restart handed the Send over %d times, want once:\n%s\nthe bridge logged:\n%s", n, second.recorded(), second.log)
	}
}
