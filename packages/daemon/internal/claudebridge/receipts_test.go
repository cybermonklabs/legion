package claudebridge

import (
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
	heldSync(t, files, "the journal's open").free()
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
