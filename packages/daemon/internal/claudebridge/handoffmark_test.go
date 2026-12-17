package claudebridge

import (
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
