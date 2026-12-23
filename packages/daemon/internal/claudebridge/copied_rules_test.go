package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// readContractsFixture decodes the fixture name of packages/contracts/fixtures into fixture, read
// by relative path as the other shared fixtures of this repository are.
func readContractsFixture(t *testing.T, name string, fixture any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	if err := json.Unmarshal(raw, fixture); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

// comparableWords and pictureSyntax copy comparableLines and its picture syntax from
// packages/contracts/src/dispatch-text-rules.ts by hand, and the contracts test of that rule reads
// the same rows: a change to the rule that this copy does not follow is red on this side.
func TestComparableWordsReadsTheContractsFixture(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name  string   `json:"name"`
			Text  string   `json:"text"`
			Lines []string `json:"lines"`
		} `json:"cases"`
	}
	readContractsFixture(t, "comparable-lines.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("comparable-lines.json holds no case")
	}
	for _, c := range fixture.Cases {
		if got, want := comparableWords(c.Text), strings.Join(c.Lines, "\n"); got != want {
			t.Errorf("%s:\ncomparableWords(%q)\n= %q\nwant %q", c.Name, c.Text, got, want)
		}
	}
}

// midTurnMessage copies claude-envoy's claudeMidTurnMessage (packages/claude-envoy/src/claude-rows.ts)
// by hand, and claude-envoy's test of that reading reads the same rows: a change to the wrapper
// either side reads that the other does not follow is red on the side that did not move.
func TestMidTurnMessageReadsTheContractsFixture(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name  string  `json:"name"`
			Text  string  `json:"text"`
			Words *string `json:"words"`
		} `json:"cases"`
	}
	readContractsFixture(t, "claude-mid-turn-message.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("claude-mid-turn-message.json holds no case")
	}
	for _, c := range fixture.Cases {
		got, ok := midTurnMessage(c.Text)
		switch {
		case c.Words == nil && ok:
			t.Errorf("%s:\nmidTurnMessage(%q)\n= %q, true\nwant no wrapper", c.Name, c.Text, got)
		case c.Words != nil && (!ok || got != *c.Words):
			t.Errorf("%s:\nmidTurnMessage(%q)\n= %q, %t\nwant %q, true", c.Name, c.Text, got, ok, *c.Words)
		}
	}
}

// TestHeldSendRepliesReadTheContractsFixture holds the reply texts and the unreached rule this
// bridge copies from claude-envoy to fixtures/handled-send-replies.json, which claude-envoy's
// tests/handled-send-replies.test.ts reads against the TypeScript: the withdrawal reply also as
// withdrawn reads a failed attempt that carries it.
func TestHeldSendRepliesReadTheContractsFixture(t *testing.T) {
	var fixture struct {
		Replies struct {
			NativeWriteUnknown string            `json:"native_write_unknown"`
			GivenUp            map[string]string `json:"given_up"`
			BridgeWithdrew     struct {
				Reason string `json:"reason"`
				Reply  string `json:"reply"`
			} `json:"bridge_withdrew"`
		} `json:"replies"`
		Session     string         `json:"session"`
		Message     string         `json:"message"`
		Envelope    string         `json:"envelope"`
		BaseAttempt map[string]any `json:"base_attempt"`
		Cases       []struct {
			Name    string              `json:"name"`
			Attempt map[string]any      `json:"attempt"`
			Replies []heldThreadMessage `json:"replies"`
			Want    *string             `json:"want"`
		} `json:"cases"`
	}
	readContractsFixture(t, "handled-send-replies.json", &fixture)
	if cannotTellReply != fixture.Replies.NativeWriteUnknown {
		t.Errorf("cannotTellReply = %q, want %q", cannotTellReply, fixture.Replies.NativeWriteUnknown)
	}
	if !maps.Equal(givenUpReplies, fixture.Replies.GivenUp) {
		t.Errorf("givenUpReplies = %q, want %q", givenUpReplies, fixture.Replies.GivenUp)
	}
	withdrew := fixture.Replies.BridgeWithdrew
	if got := withdrawalReply(withdrew.Reason); got != withdrew.Reply {
		t.Errorf("withdrawalReply(%q) = %q, want %q", withdrew.Reason, got, withdrew.Reply)
	}
	if failed := (heldDelivery{State: "failed", Error: &withdrew.Reply}); !failed.withdrawn() {
		t.Errorf("withdrawn reads no withdrawal in a failed attempt whose error is %q", withdrew.Reply)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("handled-send-replies.json holds no case")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, c := range fixture.Cases {
		fields := maps.Clone(fixture.BaseAttempt)
		fields["created_at"], fields["accepted_at"] = now, now
		maps.Copy(fields, c.Attempt)
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var attempt heldDelivery
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatalf("%s: decode the attempt: %v", c.Name, err)
		}
		thread := heldThread{Replies: c.Replies}
		thread.ID = fixture.Message
		thread.Author.Kind = "user"
		thread.Deliveries = []heldDelivery{attempt}
		want := c.Want != nil && *c.Want == "turn"
		if got := thread.unreached(fixture.Message, fixture.Session, fixture.Envelope); got != want {
			t.Errorf("%s: unreached = %t, want %t (the fixture's want is %v)", c.Name, got, want, c.Want)
		}
	}
}

// TestInboxRowIDsReadTheContractsFixture holds heldTag, heldAttemptOf, inboxAttemptMax and
// familyOf to claude-envoy's row ids (src/inbox-uuid.ts) in fixtures/inbox-row-ids.json, whose
// tags and rows claude-envoy's tests/inbox-row-ids.test.ts computes: each tag is heldTag's, each
// row reads back as its attempt and is of its tag's family, each uppercase row reads as its
// attempt, each refused row reads as no attempt, and a family spans exactly the low bits that
// attempt_max fills.
func TestInboxRowIDsReadTheContractsFixture(t *testing.T) {
	var fixture struct {
		AttemptMax uint32 `json:"attempt_max"`
		Rows       []struct {
			Name    string `json:"name"`
			Message string `json:"message"`
			Attempt int    `json:"attempt"`
			Tag     string `json:"tag"`
			Row     string `json:"row"`
		} `json:"rows"`
		Uppercase []struct {
			Name    string `json:"name"`
			Message string `json:"message"`
			Attempt int    `json:"attempt"`
			Row     string `json:"row"`
		} `json:"uppercase"`
		Refused []struct {
			Name    string `json:"name"`
			Message string `json:"message"`
			Row     string `json:"row"`
		} `json:"refused"`
	}
	readContractsFixture(t, "inbox-row-ids.json", &fixture)
	if len(fixture.Rows) == 0 || len(fixture.Uppercase) == 0 || len(fixture.Refused) == 0 {
		t.Fatal("inbox-row-ids.json holds no row, no uppercase row or no refused row")
	}
	if inboxAttemptMax != fixture.AttemptMax {
		t.Errorf("inboxAttemptMax = %#x, claude-envoy's ATTEMPT_MAX %#x", inboxAttemptMax, fixture.AttemptMax)
	}
	family := func(id string) uuidFamily {
		t.Helper()
		f, ok := familyOf(id)
		if !ok {
			t.Fatalf("familyOf(%q) reads no UUID", id)
		}
		return f
	}
	for _, row := range fixture.Rows {
		if tag := heldTag(row.Message); tag != row.Tag {
			t.Errorf("%s: heldTag(%q) = %q, want %q", row.Name, row.Message, tag, row.Tag)
		}
		want := HeldAttempt{MessageID: row.Message, Attempt: row.Attempt}
		if got, ok := heldAttemptOf(row.Row, row.Tag, row.Message); !ok || got != want {
			t.Errorf("%s: heldAttemptOf(%q) = %+v, %t; want %+v", row.Name, row.Row, got, ok, want)
		}
		if family(row.Row) != family(row.Tag) {
			t.Errorf("%s: familyOf puts row %s outside its tag %s's family", row.Name, row.Row, row.Tag)
		}
	}
	for _, row := range fixture.Uppercase {
		want := HeldAttempt{MessageID: row.Message, Attempt: row.Attempt}
		if got, ok := heldAttemptOf(row.Row, heldTag(row.Message), row.Message); !ok || got != want {
			t.Errorf("%s: heldAttemptOf(%q) = %+v, %t; want %+v", row.Name, row.Row, got, ok, want)
		}
	}
	for _, row := range fixture.Refused {
		if got, ok := heldAttemptOf(row.Row, heldTag(row.Message), row.Message); ok {
			t.Errorf("%s: heldAttemptOf(%q) = %+v, want no attempt", row.Name, row.Row, got)
		}
	}
	tag := fixture.Rows[0].Tag
	flipped := func(bits uint32) string {
		low, err := strconv.ParseUint(tag[28:], 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s%08x", tag[:28], uint32(low)^bits)
	}
	if family(flipped(fixture.AttemptMax)) != family(tag) || family(flipped(fixture.AttemptMax+1)) == family(tag) {
		t.Errorf("familyOf's family is not the low bits attempt_max %#x fills", fixture.AttemptMax)
	}
}

// TestFailureNoticesReadTheContractsFixture holds noticeHeader, noticeEvent, noticeSend and
// toonString to the notices envoy-client's relay writes (envoyNoticeText of failureNoticeFields,
// packages/envoy-client/src/delivery-ledger.ts), which its src/__tests__/failure-notices.test.ts
// writes to fixtures/envoy-failure-notices.json: each notice's event id, and the person's Send it
// names where it names one, quoted or not.
func TestFailureNoticesReadTheContractsFixture(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name   string `json:"name"`
			Notice struct {
				EventID string `json:"eventId"`
				Send    *struct {
					MessageID string `json:"messageId"`
					Attempt   int    `json:"attempt"`
				} `json:"send"`
			} `json:"notice"`
			Text string `json:"text"`
		} `json:"cases"`
	}
	readContractsFixture(t, "envoy-failure-notices.json", &fixture)
	sent := false
	for _, c := range fixture.Cases {
		d := delivery{id: "notice-" + c.Notice.EventID, content: c.Text}
		if event, ok := noticeEvent(d); !ok || event != c.Notice.EventID {
			t.Errorf("%s: noticeEvent = %q, %t; want %q", c.Name, event, ok, c.Notice.EventID)
		}
		message, attempt, ok := noticeSend(d)
		switch send := c.Notice.Send; {
		case send == nil && ok:
			t.Errorf("%s: noticeSend = %q, %d; want no Send", c.Name, message, attempt)
		case send != nil && (!ok || message != send.MessageID || attempt != send.Attempt):
			t.Errorf("%s: noticeSend = %q, %d, %t; want %q, %d", c.Name, message, attempt, ok, send.MessageID, send.Attempt)
		}
		sent = sent || c.Notice.Send != nil
	}
	if len(fixture.Cases) == 0 || !sent {
		t.Fatal("envoy-failure-notices.json holds no notice of a person's Send")
	}
}

// inboxProtocol is fixtures/legion-inbox-protocol.json: the inbox protocol of claude-envoy's
// src/legion-inbox.ts, whose tests/legion-inbox-protocol.test.ts writes its variables, lines and
// acks from the plugin's own code and reads each answer and receipts line as the plugin does.
type inboxProtocol struct {
	Variables    map[string]string          `json:"variables"`
	Lines        map[string]json.RawMessage `json:"lines"`
	Answers      map[string]json.RawMessage `json:"answers"`
	StopAnswers  map[string]json.RawMessage `json:"stop_answers"`
	TurnStates   map[string]json.RawMessage `json:"turn_states"`
	ReceiptLines map[string]json.RawMessage `json:"receipt_lines"`
	Acks         map[string]json.RawMessage `json:"acks"`
}

// decodeEvery decodes raw, a line of the fixture, into v, one of the bridge's types, and fails
// where v declares no member raw holds, or where v encoded again gives a member of raw another
// value: a member the plugin writes that the bridge does not read, or reads under another name.
func decodeEvery(t *testing.T, what string, raw json.RawMessage, v any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		t.Fatalf("%s: the bridge's %T does not read %s: %v", what, v, raw, err)
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: encode %T: %v", what, v, err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	for member, value := range want {
		if !reflect.DeepEqual(got[member], value) {
			t.Errorf("%s: the bridge's %T reads %s as %v, want %v", what, v, member, got[member], value)
		}
	}
}

// sameLine fails unless got, a line the bridge wrote, is want, the fixture's, member for member.
func sameLine(t *testing.T, what string, got []byte, want json.RawMessage) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: the bridge wrote %q: %v", what, got, err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s: the bridge wrote %s, want %s", what, bytes.TrimSpace(got), want)
	}
}

// servedConn is one inbox connection the bridge serves: the event its first line handed the
// bridge's loop, the events its later lines hand it, and the connection's client end.
type servedConn struct {
	first  event
	events <-chan event
	conn   net.Conn
	reader *bufio.Reader
}

// servedLine serves one inbox connection on which a client writes line.
func servedLine(t *testing.T, line json.RawMessage) servedConn {
	t.Helper()
	client, server := net.Pipe()
	events := make(chan event, 1)
	stop := make(chan struct{})
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveInbox(server, events, stop, wallClock{}, log.New(io.Discard, "", 0))
	}()
	t.Cleanup(func() {
		close(stop)
		_ = client.Close()
		<-served
	})
	c := servedConn{events: events, conn: client, reader: bufio.NewReader(client)}
	c.write(t, line)
	c.first = c.next(t, "the event of the line")
	return c
}

// write writes line as a client does, on one line of its own, and apart, since a pipe's write
// waits for its read.
func (c servedConn) write(t *testing.T, line json.RawMessage) {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, line); err != nil {
		t.Fatalf("compact %s: %v", line, err)
	}
	compact.WriteByte('\n')
	go func() { _, _ = c.conn.Write(compact.Bytes()) }()
}

// next is the next event a line of the connection hands the bridge's loop. serveInbox hands it as
// it reads the line, so a line it reads as no event, as one it refuses, fails here at once.
func (c servedConn) next(t *testing.T, what string) event {
	t.Helper()
	return testwait.ReceiveWithin(t, 10*time.Second, what, "serveInbox hands a line's event to the loop as soon as it reads the line", c.events)
}

// read reads the next line the bridge writes on the connection.
func (c servedConn) read(t *testing.T) []byte {
	t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read what the bridge wrote: %v", err)
	}
	return line
}

// TestInboxProtocolReadsTheContractsFixture holds the bridge's copy of claude-envoy's inbox
// protocol to fixtures/legion-inbox-protocol.json: the variables, each line served as a client
// writes it, each answer, turn state and receipts line written through the bridge's types on the
// connection that asked for it, with the codes and words the bridge decides by, and the ack the
// plugin writes in place of the handoff line's where Dispatch refuses the handoff record for good.
func TestInboxProtocolReadsTheContractsFixture(t *testing.T) {
	var protocol inboxProtocol
	readContractsFixture(t, "legion-inbox-protocol.json", &protocol)

	if want := map[string]string{
		"inbox": InboxVariable, "stop": InboxStopVariable, "attempt_rows": InboxAttemptRowsVariable,
		"receipts": InboxReceiptsVariable, "waiting": InboxWaitingVariable,
	}; !maps.Equal(protocol.Variables, want) {
		t.Errorf("the plugin's variables are %v, the bridge's %v", protocol.Variables, want)
	}

	lines := map[string]inboxLine{}
	for name, raw := range protocol.Lines {
		var line inboxLine
		decodeEvery(t, name+" line", raw, &line)
		lines[name] = line
	}

	t.Run("delivery", func(t *testing.T) {
		line := lines["delivery"]
		d := servedLine(t, protocol.Lines["delivery"]).first.delivery
		if d == nil {
			t.Fatal("the bridge reads the delivery line as no delivery")
		}
		got := []any{d.id, d.uuid, d.legacy, d.message, d.published, d.stored, d.content, len(d.blocks), d.receipts, d.mark, d.handoffRecord, d.queuedAt}
		want := []any{line.ID, line.UUID, line.LegacyUUID, line.Message, line.PublishedAt, line.StoredAt, line.Content, len(line.Blocks), true, true, true, waitStartOf(line.WaitStart)}
		if !reflect.DeepEqual(got, want) || d.queuedAt.IsZero() {
			t.Errorf("the bridge reads the delivery line as %v, want %v", got, want)
		}
	})
	t.Run("row_seen", func(t *testing.T) {
		d := servedLine(t, protocol.Lines["row_seen"]).first.delivery
		if d == nil || !d.rowSeen || !d.receipts || d.message != lines["row_seen"].Message {
			t.Errorf("the bridge reads the row_seen line as %+v, want a marked line of message %s seen", d, lines["row_seen"].Message)
		}
	})
	t.Run("waiting", func(t *testing.T) {
		line := lines["waiting"]
		if line.WaitingCode != waitingUndecided {
			t.Errorf("the plugin announces an undecided frame with reason %q, the bridge reads %q", line.WaitingCode, waitingUndecided)
		}
		a := servedLine(t, protocol.Lines["waiting"]).first.announce
		if a == nil || !a.undecided || a.d.uuid != line.UUID || a.d.legacy != line.LegacyUUID || a.d.message != line.Message || a.d.queuedAt.IsZero() {
			t.Errorf("the bridge reads the waiting line as %+v, want the undecided frame %s", a, line.UUID)
		}
	})
	t.Run("turns", func(t *testing.T) {
		c := servedLine(t, protocol.Lines["turns"])
		w := c.first.watch
		if w == nil || w.id != lines["turns"].ID {
			t.Fatalf("the bridge reads the turns line as no watch of %s", lines["turns"].ID)
		}
		for name, turn := range map[string]string{"running": "turn-1", "idle": ""} {
			var state turnState
			decodeEvery(t, name+" turn state", protocol.TurnStates[name], &state)
			w.updates <- turn
			sameLine(t, name+" turn state", c.read(t), protocol.TurnStates[name])
		}
	})
	for name, answer := range protocol.StopAnswers {
		t.Run("stop answered "+name, func(t *testing.T) {
			c := servedLine(t, protocol.Lines["stop"])
			line, stop := lines["stop"], c.first.stop
			if stop == nil || stop.turn != line.Turn || line.WaitMS == nil || stop.wait != time.Duration(*line.WaitMS)*time.Millisecond {
				t.Fatalf("the bridge reads the stop line as %+v, want a stop of turn %s", stop, line.Turn)
			}
			var a InboxAnswer
			decodeEvery(t, name+" stop answer", answer, &a)
			if want := map[string]string{"stopped": stopStopped, "nothing": stopNothing, "not_taken": stopNotTaken}[name]; a.Outcome != want || want == "" {
				t.Errorf("the plugin reads a stop's %s answer as outcome %q, the bridge writes %q", name, a.Outcome, want)
			}
			stop.answer <- a
			sameLine(t, name+" stop answer", c.read(t), answer)
		})
	}

	codes := map[string]string{
		"undecided": codeUndecided, "take_unrecorded": codeTakeUnrecorded, "frame_unrecorded": codeFrameUnrecorded,
		"legacy_unknown": codeLegacyUnknown, "superseded": codeSuperseded, "transcript_unread": codeTranscriptUnread,
		"withdrawn": codeWithdrawn,
	}
	drops := map[string]string{"dropped_by_hook": droppedByHook, "dropped_at_prompt_check": droppedAtPromptCheck}
	for name, answer := range protocol.Answers {
		t.Run("answered "+name, func(t *testing.T) {
			var a InboxAnswer
			decodeEvery(t, name+" answer", answer, &a)
			switch {
			case name == "taken":
				if !a.OK || a.RowUUID == "" {
					t.Errorf("the plugin reads a take as %+v, want ok and the row it was taken under", a)
				}
			case codes[name] != "":
				if a.Code != codes[name] {
					t.Errorf("the plugin reads the %s answer by code %q, the bridge writes %q", name, a.Code, codes[name])
				}
			case drops[name] != "":
				if a.Drop != drops[name] {
					t.Errorf("the plugin reads the %s answer by drop %q, the bridge writes %q", name, a.Drop, drops[name])
				}
			default:
				t.Errorf("the plugin reads an answer %s the bridge has no copy of", name)
			}
			if name == "transcript_unread" && (a.Taken == nil || a.Taken.Reason != takenTurnIncomplete || a.Taken.ToolRecord != takenToolsNamed) {
				t.Errorf("the plugin reads the report of a take with its turn incomplete as %+v, the bridge writes reason %q and tool record %q", a.Taken, takenTurnIncomplete, takenToolsNamed)
			}
			c := servedLine(t, protocol.Lines["delivery"])
			c.first.delivery.answer <- a
			sameLine(t, name+" answer", c.read(t), answer)
		})
	}

	t.Run("receipts", func(t *testing.T) {
		c := servedLine(t, protocol.Lines["receipts"])
		w := c.first.receipts
		if w == nil || w.id != lines["receipts"].ID || !w.unsynced || !w.taken || !w.rehand || !w.handoff {
			t.Fatalf("the bridge reads the receipts line %s as %+v, want a connection that reads every line", protocol.Lines["receipts"], w)
		}
		kinds := map[string]string{
			"settled": JournalAckSettled, "refused": JournalAckRefused, "transcript_unread": JournalAckUnsynced,
			"taken": JournalAckTaken, "handoff": receiptHandoff, "rehand": receiptRehand,
		}
		for _, name := range slices.Sorted(maps.Keys(protocol.ReceiptLines)) {
			raw := protocol.ReceiptLines[name]
			var line receiptLine
			decodeEvery(t, name+" receipts line", raw, &line)
			if kinds[name] == "" || line.Kind != kinds[name] {
				t.Errorf("the plugin reads a %s line of kind %q, the bridge writes %q", name, line.Kind, kinds[name])
			}
			if (name == "transcript_unread" || name == "taken") && (line.Taken == nil || line.Taken.Reason != takenRowUnsaved) {
				t.Errorf("the plugin reads the report of a take whose row is unsaved as %+v, the bridge writes reason %q", line.Taken, takenRowUnsaved)
			}
			w.lines <- line
			sameLine(t, name+" receipts line", c.read(t), raw)

			var ack struct {
				Kind string `json:"kind"`
				receiptAck
			}
			decodeEvery(t, name+" ack", protocol.Acks[name], &ack)
			c.write(t, protocol.Acks[name])
			if acked := c.next(t, "the ack of the "+name+" line").ack; acked == nil || *acked != ack.receiptAck || acked.Of != kinds[name] {
				t.Errorf("the bridge reads the plugin's ack of a %s line as %+v, want %+v of %q", name, acked, ack.receiptAck, kinds[name])
			}
		}
	})
	t.Run("handoff refused", func(t *testing.T) {
		raw, written := protocol.Acks["handoff_refused"]
		if !written {
			t.Fatal("the fixture holds no handoff_refused ack, which the plugin writes in place of the handoff line's ack where Dispatch refuses the handoff record for good")
		}
		for name := range protocol.Acks {
			if _, line := protocol.ReceiptLines[name]; !line && name != "handoff_refused" {
				t.Errorf("the plugin writes an ack %s that answers no receipts line and the bridge has no copy of", name)
			}
		}
		var handoff receiptLine
		decodeEvery(t, "handoff receipts line", protocol.ReceiptLines["handoff"], &handoff)
		var ack struct {
			Kind string `json:"kind"`
			receiptAck
		}
		decodeEvery(t, "handoff_refused ack", raw, &ack)
		if ack.Kind != "ack" || ack.ID != handoff.ID || ack.UUID != handoff.UUID || ack.Count != 0 {
			t.Errorf("the plugin's handoff_refused ack is %s, want an ack of the handoff line %s/%s with no refusal number", raw, handoff.ID, handoff.UUID)
		}
		c := servedLine(t, protocol.Lines["receipts"])
		c.write(t, raw)
		if acked := c.next(t, "the handoff_refused ack").ack; acked == nil || *acked != ack.receiptAck || acked.Of != receiptHandoffRefused {
			t.Errorf("the bridge reads the plugin's handoff_refused ack as %+v, want %+v of %q", acked, ack.receiptAck, receiptHandoffRefused)
		}
	})
}
