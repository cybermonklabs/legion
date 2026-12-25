package claudebridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const otherUUID = "55555555-5555-4555-8555-555555555555"

const commandUUID = "c3df2f14-5c07-4dea-a67d-286e836370ac"

func playScript(spec string, msg fakeClaudeInput, emit func(any), released func(string), read func() (fakeClaudeInput, error)) bool {
	self := msg.UUID
	wroteRow := false
	for _, step := range strings.Split(spec, ",") {
		name, arg, _ := strings.Cut(step, ":")
		switch name {
		case "rec":
			n, err := strconv.Atoi(arg)
			lines := stopFixture(soakRecording)
			if err != nil || n < soakFirstLine || n-soakFirstLine >= len(lines) {
				return false
			}
			fmt.Fprintf(os.Stdout, "%s\n", lines[n-soakFirstLine])
		case "line":
			fmt.Fprintf(os.Stdout, "%s\n", arg)
		case "queued", "started", "completed", "cancelled":
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": self, "state": name})
		case "command":
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": commandUUID, "state": arg})
		case "init":
			init := map[string]any{"type": "system", "subtype": "init", "session_id": "s"}
			if arg == "self" {
				init["user_message_uuids"] = []string{self}
			}
			emit(init)
		case "echo":
			if !wroteRow && arg != "lost" {
				appendTakenRow(self, msg.Message)
				wroteRow = true
			}
			emit(map[string]any{"type": "user", "message": msg.Message, "uuid": self, "isReplay": true})
		case "row":
			if wroteRow {
				continue
			}
			wroteRow = true
			if appendTranscriptRow(self, msg.Message) != nil {
				return false
			}
		case "fold", "foldid":
			attachment := map[string]any{"type": "queued_command", "source_uuid": self, "delivery_id": otherUUID}
			if name == "foldid" {
				attachment["source_uuid"], attachment["delivery_id"] = otherUUID, self
			}
			if appendTranscript(map[string]any{"type": "attachment", "uuid": "fold-" + self, "attachment": attachment}) != nil {
				return false
			}
		case "removed":
			reason, whose, _ := strings.Cut(arg, ":")
			command := self
			if whose == "other" {
				command = otherUUID
			}
			removal := map[string]any{"type": "queue-operation", "operation": "remove",
				"timestamp": "2026-12-13T18:46:40.512Z", "sessionId": "s", "commandUuid": command}
			if reason != "" {
				removal["reason"] = reason
			}
			if appendTranscript(removal) != nil {
				return false
			}
		case "blocked":
			emit(map[string]any{"type": "system", "subtype": "informational", "level": "warning", "prevent_continuation": true,
				"content":               "UserPromptSubmit operation blocked by hook:\nthe test blocks this prompt",
				"prompt_submit_outcome": map[string]any{"kind": "blocked_by_hook", "prompt_kept": false, "reason": "the test blocks this prompt"}})
		case "assistant":
			emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
				"content": []map[string]any{{"type": "text", "text": "done"}}}})
		case "tool":
			id, name, named := strings.Cut(arg, "=")
			if !named {
				name = id
			}
			emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "id": "msg_" + id,
				"content": []map[string]any{{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}}}})
		case "blob", "toolblob", "errorblob", "responseblob":
			n, err := strconv.Atoi(arg)
			if err != nil || n < 0 {
				return false
			}
			prefix, suffix := `{"type":"user","message":{"content":[{"type":"tool_result","content":"`, "\"}]}}\n"
			switch name {
			case "toolblob":
				prefix, suffix = `{"type":"assistant","message":{"id":"msg_big","content":[{"type":"tool_use","id":"toolu_big","name":"big_tool","input":{"value":"`, "\"}}]}}\n"
			case "errorblob":
				prefix = `{"type":"result","subtype":"error_during_execution","terminal_reason":"api_error","api_error_status":529,"is_error":true,"num_turns":1,"user_message_uuids":["` + self + `"],"errors":["`
				suffix = "\"]}\n"
			case "responseblob":
				prefix, suffix = `{"type":"control_response","response":{"request_id":"`+interruptPrefix+`large-`, "\",\"subtype\":\"success\"}}\n"
			}
			if _, err := io.WriteString(os.Stdout, prefix); err != nil {
				return false
			}
			part := strings.Repeat("x", 32<<10)
			for n > 0 {
				written, err := io.WriteString(os.Stdout, part[:min(n, len(part))])
				if err != nil {
					return false
				}
				n -= written
			}
			if _, err := io.WriteString(os.Stdout, suffix); err != nil {
				return false
			}
			if fakeRecord(name+" complete") != nil {
				return false
			}
		case "waitinterrupt":
			input, err := read()
			for err == nil && input.Type == "control_request" && input.Request.Subtype == "cancel_async_message" {
				emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success",
					"request_id": input.RequestID, "response": map[string]any{"cancelled": false}}})
				input, err = read()
			}
			if err != nil || !input.isInterrupt() {
				return false
			}
			if fakeRecord("interrupt observed") != nil {
				return false
			}
			emit(map[string]any{"type": "control_response", "response": map[string]any{"request_id": input.RequestID, "subtype": "success"}})
		case "gate":
			released(arg)
		case "model":
			if !modelCall(arg == "hold") {
				return false
			}
		case "toolmodel":
			if !startToolModel(arg) {
				return false
			}
		case "readmodel":
			n, err := io.Copy(io.Discard, heldModel)
			_ = heldModel.Close()
			if err != nil || fakeRecord(fmt.Sprintf("model read %d", n)) != nil {
				return false
			}
		case "flood":
			n, err := strconv.Atoi(arg)
			if err != nil {
				return false
			}
			text := strings.Repeat("x", 1024)
			for range n {
				emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
					"content": []map[string]any{{"type": "text", "text": text}}}})
			}
			if fakeRecord(fmt.Sprintf("flooded %d", n)) != nil {
				return false
			}
		case "result":
			names, rest, _ := strings.Cut(arg, ":")
			turnsText, refused, _ := strings.Cut(rest, ":")
			turns, err := strconv.Atoi(turnsText)
			if err != nil {
				return false
			}
			line := map[string]any{"type": "result", "subtype": "success", "is_error": false, "num_turns": turns}
			switch names {
			case "self":
				line["user_message_uuids"] = []string{self}
			case "other":
				line["user_message_uuids"] = []string{otherUUID}
			case "both":
				line["user_message_uuids"] = []string{self, otherUUID}
			case "empty":
				line["user_message_uuids"] = []string{}
			case "none":
			default:
				return false
			}
			switch refused {
			case "pc", "pcstop":
				line["subtype"], line["is_error"] = "error_during_execution", true
				line["errors"] = []string{"prompt_check: the turn was stopped before its prompt was checked"}
			case "stop":
				line["subtype"], line["is_error"] = "error_during_execution", true
				line["errors"] = []string{"[ede_diagnostic] result_type=user last_content_type=n/a stop_reason=null"}
			}
			if refused == "pcstop" || refused == "stop" {
				line["terminal_reason"] = "aborted_streaming"
			}
			emit(line)
		default:
			return false
		}
	}
	return true
}

var heldModel io.ReadCloser

func modelCall(hold bool) bool {
	resp, err := http.Post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", "application/json", strings.NewReader(`{"model":"fake"}`))
	if err != nil {
		_ = fakeRecord("model failed " + err.Error())
		return false
	}
	if hold {
		heldModel = resp.Body
		return fakeRecord(fmt.Sprintf("model %d held", resp.StatusCode)) == nil
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return err == nil && fakeRecord(fmt.Sprintf("model %d %s", resp.StatusCode, body)) == nil
}

func fakeRecord(line string) error {
	file, err := os.OpenFile(os.Getenv("FAKE_CLAUDE_RECORD"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, line)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func appendTranscript(row map[string]any) error {
	path := fakeTranscript()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	line, err := json.Marshal(row)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

var readAhead = []string{"FAKE_CLAUDE_READ_AHEAD=1"}

var noLifecycle = []string{"FAKE_CLAUDE_NO_LIFECYCLE=1"}

const preLifecycleVersion = "2.0.0"

func (c *inboxClient) undecidedAnswer(id string) {
	c.t.Helper()
	if got := c.answer(); got.ID != id || got.OK || got.Code != codeUndecided {
		c.t.Fatalf("answer = %+v, want %s answered %s", got, id, codeUndecided)
	}
}

func (r *rig) takenByEchoOrRow(id string) {
	r.t.Helper()
	prefix := "Envoy delivery " + id + " is taken: its "
	r.logged(prefix)
	log := r.log.String()
	evidence, _, _ := strings.Cut(log[strings.Index(log, prefix)+len(prefix):], "\n")
	if evidence != JournalEvidenceEcho && evidence != JournalEvidenceRow {
		r.t.Fatalf("Envoy delivery %s is taken by its %s, want its echo or its row; the bridge logged:\n%s", id, evidence, log)
	}
}

func marked(id, uuid, content string) map[string]any {
	return map[string]any{"id": id, "uuid": uuid, "message": "dispatch-" + id, "content": content, "take_receipts": true}
}

const (
	soakRecording = "e6-soak-310.jsonl"
	soakFirstLine = 32
)

func soakLine(n int, script string) InboxDelivery {
	return map[int]InboxDelivery{
		10: {ID: "delivery-5e5e1083-dd9d-4ca4-a70e-ad48b60e5fd7", UUID: "412bb57f-fa7a-482e-b127-2033b71e446d", Message: "61f1e410-267a-4545-96f5-c3eebc5a28f1"},
		11: {ID: "delivery-461c9df4-dd69-40e6-b2ee-83420d80e9e9", UUID: "ec5de65a-7fa1-4f66-b398-fe46ba552c02", Message: "d867afb4-93eb-4076-8013-a15f5b828924"},
		12: {ID: "delivery-44bfed28-76dc-4971-b4d1-6433ad6cd67e", UUID: "37b86819-a67d-4f58-b251-08ef1436a604", Message: "55618013-ef09-45fa-9d3e-c85b1ff54330"},
	}[n].withContent("script " + script)
}

func (d InboxDelivery) withContent(content string) InboxDelivery {
	d.Content = content
	return d
}

func TestAnotherTurnsResultBeforeTheTakeDecidesNothing(t *testing.T) {
	const background = "rec:42,rec:43,rec:44,gate:first,rec:45,gate:second,rec:46,rec:48,rec:49,rec:50,rec:51,rec:52"
	for _, row := range []struct {
		name, send string
		next, late bool
	}{
		{name: "the completion turn first, as recorded", send: background, late: true},
		{name: "the completion turn first, the next Send queued, as recorded", send: background, next: true, late: true},
		{name: "control: the Send taken first", send: "rec:42,rec:46,rec:48,gate:first,rec:49,rec:50,rec:51,rec:52,gate:second,rec:43,rec:44,rec:45"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRigWithEnv(t, readAhead, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(soakLine(10, "rec:32,rec:33,rec:34,rec:35,rec:36,rec:37,rec:38,rec:39,gate:soak-10-result,rec:40,rec:41"))
			r.waitFor("Claude Code to read the first Send", func() bool { return r.writes(soakLine(10, "").UUID) == 1 })
			send := soakLine(11, row.send)
			inbox.writeLine(send)
			r.logged("Envoy delivery " + send.ID + " waits for the next step")
			r.release("soak-10-result")
			if answer := inbox.answer(); answer != (InboxAnswer{ID: soakLine(10, "").ID, OK: true}) {
				t.Fatalf("the first Send was answered %+v, want taken", answer)
			}
			next := soakLine(12, "rec:47,rec:53,rec:54,rec:55,rec:56,rec:57,rec:58")
			if row.next {
				r.waitFor("Claude Code to read the Send", func() bool { return r.writes(send.UUID) == 1 })
				inbox.writeLine(next)
				r.logged("Envoy delivery " + next.ID + " waits")
			}
			r.release("first")
			if row.late {
				inbox.noAnswer()
				if n := r.writes(next.UUID); n != 0 {
					t.Fatalf("the next Send was written into the queue that still holds the Send:\n%s", r.recorded())
				}
			}
			r.release("second")
			if answer := inbox.answer(); answer != (InboxAnswer{ID: send.ID, OK: true}) {
				t.Fatalf("the Send was answered %+v, want taken once Claude Code wrote its echo; the bridge logged:\n%s", answer, r.log)
			}
			if row.next {
				if answer := inbox.answer(); answer != (InboxAnswer{ID: next.ID, OK: true}) {
					t.Fatalf("the next Send was answered %+v, want taken; the bridge logged:\n%s", answer, r.log)
				}
				if n := r.writes(next.UUID); n != 1 {
					t.Fatalf("the bridge wrote the next Send %d times, want once:\n%s", n, r.recorded())
				}
			}
			inbox.noAnswer()
			if n := r.writes(send.UUID); n != 1 {
				t.Fatalf("the bridge wrote the Send %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

func TestEachKindOfTakeEvidenceAnswersTaken(t *testing.T) {
	for _, row := range []struct {
		name, script string
		taken        bool
	}{
		{name: "its own row", script: "queued,started,init,row,assistant,result:none:1,completed", taken: true},
		{name: "a fold attachment naming its attempt", script: "queued,started,init,fold,assistant,result:none:1,completed", taken: true},
		{name: "a result naming it alone", script: "queued,started,init,assistant,row,result:self:1,completed", taken: true},
		{name: "a fold attachment whose delivery_id alone is its uuid", script: "queued,started,init,foldid,assistant,result:none:1,completed"},
		{name: "a result naming it beside another input", script: "queued,started,init,assistant,result:both:1,completed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--session-id", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "script "+row.script))
			r.stepEnds()
			if row.taken {
				r.takenOnceSynced(inbox, "send")
			} else {
				inbox.noAnswer()
				clock.raise(5 * unreadBound)
				inbox.undecidedAnswer("send")
			}
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the delivery %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

func TestAPromptCheckResultAnswersNotTakenAndTheRedeliveryRunsUnderARowOfItsOwn(t *testing.T) {
	leftForGood(t, "script queued,started,init,result:self:0:pc,cancelled", droppedAtPromptCheck)
}

func TestARedeliveryOfALineAHookDroppedRunsUnderARowOfItsOwn(t *testing.T) {
	leftForGood(t, "script queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1", droppedByHook)
}

func TestASendAHookBlocksAtItsTurnsStartIsNotTakenAndRunsUnderARowOfItsOwn(t *testing.T) {
	leftForGood(t, "script queued,started,init:self,blocked,result:self:0,completed", droppedByHook)
}

func TestASuccessWithNoTurnAndNoHooksBlockDecidesNothing(t *testing.T) {
	r := cancelRig(t, &stopClock{}, nil)
	receipts := r.rehandReceipts("receipts")
	inbox := r.dialInbox()
	inbox.writeLine(rehanded("send", dispatchUUID, "script queued,started,init:self,row,result:self:0,completed"))
	takenUnder(t, r, inbox, receipts, "send", "")
	if record := r.journalHolds(JournalTake, dispatchUUID); record == nil || record.Evidence != JournalEvidenceRow {
		t.Fatalf("the Send's take record is %+v, want its row's", record)
	}
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the Send %d times, want once:\n%s", n, claudeRead(r.recorded()))
	}
}

func leftForGood(t *testing.T, script, drop string) {
	t.Helper()
	for _, row := range []struct {
		name string
		mark bool
	}{
		{name: "marked rehand_uuid", mark: true},
		{name: "an older plugin's line", mark: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := cancelRig(t, &stopClock{}, nil)
			line, open := marked, r.receiptsReading
			if row.mark {
				line, open = rehanded, r.rehandReceipts
			}
			receipts := open("receipts")
			inbox := r.dialInbox()
			inbox.writeLine(line("send", dispatchUUID, script))
			switch got := inbox.lineFor("the answer of send"); {
			case got.ID == "send" && !got.OK && got.Error == errNotTaken.Error():
				if got.Drop != drop {
					t.Fatalf("the Send's not-taken answer names the drop %q, want %q", got.Drop, drop)
				}
			case got.ID == "send" && !got.OK && got.Code == codeUndecided:
				refused := receipts.lineFor("the refused line of send")
				for refused.Kind != JournalAckRefused || refused.ID != "send" {
					refused = receipts.lineFor("the refused line of send")
				}
				if refused.Drop != drop {
					t.Fatalf("the Send's refused line names the drop %q, want %q", refused.Drop, drop)
				}
			default:
				t.Fatalf("the Send got %+v, want not taken, or undecided and then its refused line; the bridge logged:\n%s", got, r.log)
			}
			n := r.dialInbox()
			inbox.writeLine(line("send", dispatchUUID, "say the redelivery runs"))
			var sendRow string
			if row.mark {
				sendRow = handedAgain(t, r, receipts, "send", dispatchUUID)
			} else {
				sendRow = unannouncedRow(t, r, "send")
			}
			takenUnder(t, r, inbox, receipts, "send", sendRow)
			n.writeLine(line("n", cancelN, sendScript))
			r.takenOnceSynced(n, "n")
			writtenInOrder(t, r, dispatchUUID, sendRow, cancelN)
			ranOnceUnder(t, r, dispatchUUID, sendRow)
		})
	}
}

func TestAFoldAttachmentTakesTheAttemptItsSourceUUIDNames(t *testing.T) {
	recorded, err := os.ReadFile(filepath.Join("testdata", "fold-attachment.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	const attempt, internal = "8721e9eb-e8fe-4319-86f4-64847a395353", "ed9fb8ee-848d-4e7b-a1ca-c8d459f32e75"
	rows, _, _, _, err := nativeFixture(t, string(recorded)).nativeWrites(nil)
	written := rows.written
	if err != nil {
		t.Fatal(err)
	}
	if _, taken := written[attempt]; !taken {
		t.Fatalf("the fold of attempt %s took nothing: %v", attempt, written)
	}
	if _, taken := written[internal]; taken {
		t.Fatalf("the fold's delivery_id %s was read as a take: %v", internal, written)
	}
}

func TestNoQueueOperationLastPromptOrDropLineIsATake(t *testing.T) {
	for _, row := range []string{
		`{"type":"queue-operation","operation":"enqueue","commandUuid":"` + dispatchUUID + `","content":"the Send's words"}`,
		`{"type":"last-prompt","lastPrompt":"the Send's words","leafUuid":"` + dispatchUUID + `"}`,
		`{"type":"system","subtype":"informational","uuid":"` + dispatchUUID + `","content":"Original prompt: the Send's words","prompt_submit_outcome":{"kind":"blocked_by_hook","prompt_kept":false}}`,
	} {
		rows, _, _, _, err := nativeFixture(t, row+"\n").nativeWrites(nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows.written) != 0 || len(rows.dropped) != 0 {
			t.Fatalf("%s took or dropped %+v", row, rows)
		}
	}
}

func TestAFinalStateAndAResultNotNamingTheFrameLeaveItUndecided(t *testing.T) {
	for _, row := range []struct{ name, script string }{
		{name: "the final state first", script: "queued,started,init,assistant,completed,result:other:1"},
		{name: "the result first", script: "queued,started,init,assistant,result:other:1,completed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRigOn(t, &stopClock{}, "-p", "--resume", sessionID)
			marks := r.dialInbox()
			marks.writeLine(marked("send", dispatchUUID, "script "+row.script))
			r.stepEnds()
			marks.undecidedAnswer("send")
			marks.writeLine(marked("send", dispatchUUID, "script "+row.script))
			marks.undecidedAnswer("send")
			plain := r.dialInbox()
			plain.writeLine(InboxDelivery{ID: "agent", UUID: exactUUID, Content: "script " + row.script})
			r.stepEnds()
			plain.noAnswer()
			r.quiet()
			if s, a := r.writes(dispatchUUID), r.writes(exactUUID); s != 1 || a != 1 {
				t.Fatalf("the bridge wrote the undecided frames %d and %d times, want each once:\n%s", s, a, r.recorded())
			}
		})
	}
}

func TestUndecidedOnlyAtTheBound(t *testing.T) {
	for _, row := range []struct {
		name, script       string
		undecided, foreign bool
	}{
		{name: "a final state and no result", script: "queued,started,init,assistant,result:none:1,completed", undecided: true},
		{name: "a frame left queued with no turn running", script: "queued,init,assistant,result:other:1", undecided: true, foreign: true},
		{name: "a frame started after a result", script: "queued,init,assistant,result:other:1,started", foreign: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--session-id", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "script "+row.script))
			if row.foreign {
				r.anotherTurnsResult()
			} else {
				r.stepEnds()
			}
			inbox.noAnswer()
			clock.raise(5 * unreadBound)
			if row.undecided {
				inbox.undecidedAnswer("send")
			} else {
				inbox.noAnswer()
			}
		})
	}
}

func TestAResultFirstWithoutAFinalStateDecidesAtTheEvidenceBound(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,assistant,result:self:0"))
	r.stepEnds()
	inbox.noAnswer()
	clock.raise(5 * unreadBound)
	if err := inbox.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := inbox.answers.ReadBytes('\n')
	if err != nil {
		t.Fatalf("no answer within 5 s of the evidence bound (%v); the bridge logged:\n%s", err, r.log)
	}
	var got InboxAnswer
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatalf("the inbox answered %q: %v", line, err)
	}
	if got.ID != "send" || got.OK || got.Code != codeUndecided {
		t.Fatalf("answer = %+v, want send answered %s", got, codeUndecided)
	}
	if r.journalHolds(JournalUndecided, dispatchUUID) == nil {
		t.Fatalf("the journal holds no undecided mark of the frame; the bridge logged:\n%s", r.log)
	}
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
	}
}

func TestALaterDeliveryWaitsForAFrameStillInClaudeCodesQueue(t *testing.T) {
	r := newRigWithEnv(t, readAhead, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"))
	r.anotherTurnsResult()
	const laterUUID = "e1111111-1111-4111-8111-111111111111"
	later := r.dialInbox()
	later.writeLine(InboxDelivery{ID: "later", UUID: laterUUID, Content: "say the later one"})
	r.logged("Envoy delivery later waits")
	r.release("start")
	r.takenOnceSynced(inbox, "send")
	r.quiet()
	if n := r.writes(laterUUID); n != 0 {
		t.Fatalf("the later delivery was written while the first ran:\n%s\nthe bridge logged:\n%s", r.recorded(), r.log)
	}
	r.release("end")
	if answer := later.answer(); answer != (InboxAnswer{ID: "later", OK: true}) {
		t.Fatalf("the later delivery was answered %+v, want taken", answer)
	}
}

func (r *rig) anotherTurnsResult() {
	r.t.Helper()
	r.expect("agent_start", nil)
	r.logged("another turn's result")
}

func TestLateEvidenceDecidesAnUndecidedFrame(t *testing.T) {
	for _, row := range []struct {
		name, late string
		want       InboxAnswer
	}{
		{name: "a singleton result", late: "result:self:1", want: InboxAnswer{ID: "agent", OK: true}},
		{name: "a prompt_check result", late: "result:self:0:pc", want: droppedAtPrompt("agent")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRigOn(t, &stopClock{}, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: "script queued,started,init,assistant,completed,result:other:1,gate:late," + row.late})
			r.stepEnds()
			inbox.noAnswer()
			r.release("late")
			if answer := inbox.answer(); answer != row.want {
				t.Fatalf("answer = %+v, want %+v", answer, row.want)
			}
		})
	}
}

func TestAReadWithoutTheRowLeavesAFrameUndecided(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	line := marked("dropped", dispatchUUID, "dropped say never taken")
	inbox.writeLine(line)
	finishTranscript(t, r.transcriptRead(held), "")
	r.stepEnds()
	finishTranscript(t, r.transcriptRead(held), "")
	r.logged("Envoy delivery dropped is not in the native transcript")
	inbox.noAnswer()
	inbox.writeLine(line)
	inbox.noAnswer()
	clock.raise(5 * unreadBound)
	inbox.undecidedAnswer("dropped")
	inbox.undecidedAnswer("dropped")
	r.quiet()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the undecided delivery %d times, want once:\n%s", n, r.recorded())
	}
}

func TestReadsThatKeepFailingLeaveAHandedOverFrameUndecided(t *testing.T) {
	for _, row := range []struct{ name, message string }{
		{name: "a person's Send", message: "dispatch-pasted"},
		{name: "an agent's message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "-p", "--session-id", sessionID)
			held := r.holdTranscriptIn("held")
			inbox := r.dialInbox()
			line := map[string]any{"id": "pasted", "uuid": dispatchUUID, "content": "dropped say never taken", "take_receipts": true}
			if row.message != "" {
				line["message"] = row.message
			}
			inbox.writeLine(line)
			r.readSucceeds(held, "", 1)
			r.stepEnds()
			r.readFails(held, 1)
			inbox.noAnswer()
			clock.raise(rereadDelay + 5*unreadBound)
			inbox.undecidedAnswer("pasted")
			inbox.writeLine(line)
			inbox.undecidedAnswer("pasted")
			r.quiet()
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the undecided frame %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

func frozenAgentPastFailedReads(t *testing.T) (*rig, *stopClock, *inboxClient, InboxDelivery, string) {
	t.Helper()
	clock := &stopClock{}
	r := startRig(t, readAhead, clock, "-p", "--session-id", sessionID)
	held := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	line := InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: frozenScript}
	inbox.writeLine(line)
	r.readSucceeds(held, "", 1)
	r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
	clock.raise(unreadBound)
	r.logged("Envoy delivery agent is undecided: Claude Code reported no state of it within " + unreadBound.String())
	r.logged("Envoy frame " + dispatchUUID + " is undecided " + unreadBound.String() + " from its hand-over")
	r.stepEnds()
	r.readFails(held, 1)
	clock.raise(unreadBound + rereadDelay)
	testwait.Holds(time.Second, 5*time.Millisecond, func() bool {
		return strings.Count(r.log.String(), "so the transcript is read again in ") >= 2
	})
	r.readFails(held, 2)
	return r, clock, inbox, line, held
}

func readsRecover(t *testing.T, path, rows string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAnUndecidedFrameWhoseReadsFailedIsTakenFromItsRowOnceReadsRecover(t *testing.T) {
	r, clock, inbox, _, held := frozenAgentPastFailedReads(t)
	readsRecover(t, held, nativeRow(dispatchUUID))
	taken := func() bool { return r.journalHolds(JournalTake, dispatchUUID) != nil }
	next := unreadBound + rereadDelay + readBackoff(2)
	clock.raise(next - time.Millisecond)
	if testwait.Holds(200*time.Millisecond, 5*time.Millisecond, taken) {
		t.Fatalf("the frame was taken before the clock's next read, due at %v; the bridge logged:\n%s", next, r.log)
	}
	clock.raise(next)
	within(t, r, "the clock's next read to take the undecided frame", taken)
	if got := inbox.answer(); got != (InboxAnswer{ID: "agent", OK: true}) {
		t.Fatalf("the agent's message got %+v, want taken", got)
	}
	takes := slices.DeleteFunc(r.journalOf(JournalTake), func(take JournalRecord) bool { return take.UUID != dispatchUUID })
	if len(takes) != 1 || takes[0].Evidence != JournalEvidenceRow {
		t.Fatalf("the journal holds the takes %+v of the frame, want one, by its row", takes)
	}
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
	}
}

func TestAnUndecidedFrameARecoveredReadFindsNoRowOfStaysUndecidedAndOwned(t *testing.T) {
	r, clock, inbox, line, held := frozenAgentPastFailedReads(t)
	readsRecover(t, held, "")
	reads := func() int { return strings.Count(r.log.String(), "bytes of the native transcript in") }
	at := unreadBound + rereadDelay + readBackoff(2)
	clock.raise(at)
	within(t, r, "the clock's next read to succeed", func() bool { return reads() >= 2 })
	for n := 3; n <= 6; n++ {
		wait := readBackoff(n)
		r.owedWait(n, wait)
		at += wait
		clock.raise(at)
		within(t, r, fmt.Sprintf("read %d of the transcript to succeed", n), func() bool { return reads() >= n })
	}
	r.owedWait(7, unreadBound)
	inbox.noAnswer()
	if take, refused := r.journalHolds(JournalTake, dispatchUUID), r.journalHolds(JournalRefused, dispatchUUID); take != nil || refused != nil {
		t.Fatalf("a read that found no row decided the frame: take %+v, refusal %+v", take, refused)
	}
	if r.journalHolds(JournalUndecided, dispatchUUID) == nil {
		t.Fatal("the journal holds no undecided mark of the frame")
	}
	inbox.writeLine(line)
	inbox.noAnswer()
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
	}
}

func TestAStoppedFrameWithNoEvidenceIsUndecidedNotWithdrawn(t *testing.T) {
	clock := &stopClock{}
	r := startRig(t, readAhead, clock, "-p", "--session-id", sessionID)
	w := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,line:send-started,gate:stopped,result:none:0,cancelled"))
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	r.logged(notJSONLogged("send-started"))
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stopped")
	r.expect("agent_end", nil)
	if got := c.answer(); got.ID != "stop" || !got.OK {
		t.Fatalf("the stop was answered %+v", got)
	}
	inbox.noAnswer()
	clock.raise(6 * unreadBound)
	inbox.undecidedAnswer("send")
	later := r.dialInbox()
	later.deliver("later", "say the later one")
	r.stepEnds()
	if got := later.answer(); got != (InboxAnswer{ID: "later", OK: true}) {
		t.Fatalf("the later delivery was answered %+v, want taken", got)
	}
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the stopped frame %d times, want once:\n%s", n, r.recorded())
	}
}

func TestAHookDroppedFoldIsNotTakenOnlyForItsCommandUUID(t *testing.T) {
	for _, row := range []struct {
		name, steps string
		want        string
	}{
		{"dropped by hook", "removed:dropped_by_hook", "refused"},
		{"another input dropped by hook", "removed:dropped_by_hook:other", "pending"},
		{"absorbed is not a refusal", "removed:absorbed_mid_turn", "pending"},
		{"unknown reason", "removed:another_reason", "pending"},
		{"missing reason", "removed:", "pending"},
		{"kept fold", "echo,fold,removed:absorbed_mid_turn", "taken"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := startRig(t, readAhead, clock, "-p", "--resume", sessionID)
			inbox := r.dialInbox()
			line := InboxDelivery{ID: "fold", UUID: dispatchUUID, Message: "fold",
				Content: "script queued,started,init," + row.steps + ",completed,assistant,result:other:1"}
			inbox.writeLine(line)
			r.stepEnds()
			switch row.want {
			case "refused":
				if got, want := inbox.answer(), (InboxAnswer{ID: "fold", Error: errNotTaken.Error(), Drop: droppedByHook}); got != want {
					t.Fatalf("the dropped fold was answered %+v, want %+v: not taken, naming the hook's drop", got, want)
				}
			case "taken":
				if got := inbox.answer(); got != (InboxAnswer{ID: "fold", OK: true}) {
					t.Fatalf("the kept fold was answered %+v, want taken", got)
				}
			default:
				clock.raise(4 * unreadBound)
				inbox.noAnswer()
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the fold %d times, want once", n)
			}
		})
	}
}

func TestAnOwnedSendClaudeCodeDidNotTakeIsHandedOverOnceMore(t *testing.T) {
	b := &bridge{log: log.New(io.Discard, "", 0), offered: map[string]struct{}{}, claimed: map[string]struct{}{}}
	withTestJournal(t, b)
	owned := delivery{id: releasedCardMessage, uuid: releasedCardMessage, message: releasedCardMessage, content: "say it", derived: true, owned: true}
	for refusals := 1; refusals <= 3; refusals++ {
		b.undecided = append(b.undecided, owned)
		b.decideNotTaken(owned.uuid, droppedByHook, "a hook dropped it")
		settleJournal(t, b)
		queued := slices.ContainsFunc(b.queue, func(q delivery) bool { return q.uuid == owned.uuid && q.owned && q.content == owned.content })
		if queued != (refusals < 3) {
			t.Fatalf("after non-take %d the owned Send is queued: %v, want %v", refusals, queued, refusals < 3)
		}
		if s := b.attempts[JournalAttempt{ID: owned.id, UUID: owned.uuid}]; s == nil || s.refused != refusals {
			t.Fatalf("after non-take %d the attempt holds %+v, want that many refusals", refusals, s)
		}
		b.queue = nil
	}
	answer := make(chan InboxAnswer, 1)
	b.answerNotTaken(delivery{id: "waiting", uuid: otherUUID, message: "dispatch-waiting", derived: true, answer: answer}, "")
	if got := <-answer; got != notTaken("waiting") {
		t.Fatalf("a line its client waits on got %+v, want not taken", got)
	}
	b.answerNotTaken(delivery{id: "card", uuid: exactUUID, message: "dispatch-card", card: releasedCardEvent}, "")
	if len(b.queue) != 0 {
		t.Fatalf("the bridge queued %+v, want nothing but an owned Send", b.queue)
	}
}

func TestAnOlderSendsLineDroppedWhileItWaitsIsAnsweredByItsNextOffer(t *testing.T) {
	b := &bridge{log: log.New(io.Discard, "", 0), offered: map[string]struct{}{}, claimed: map[string]struct{}{}}
	withTestJournal(t, b)
	answer, copied := make(chan InboxAnswer, 1), make(chan InboxAnswer, 1)
	line := delivery{id: releasedCardMessage, uuid: heldTag(releasedCardMessage), message: releasedCardMessage, content: "say it", derived: true, answer: answer}
	duplicate := line
	duplicate.answer = copied
	b.taking, b.pending = []delivery{line}, []delivery{duplicate}
	b.decideNotTaken(line.uuid, droppedAtPromptCheck, "a prompt_check result names it")
	if len(b.queue) != 1 || b.queue[0].uuid != line.uuid || b.queue[0].answer != answer || b.queue[0].owned {
		t.Fatalf("the queue holds %+v, want the line once, its answer still owed", b.queue)
	}
	if len(b.pending) != 1 || b.pending[0].answer != copied {
		t.Fatalf("pending holds %+v, want the copy of the line waiting for the line's next offer", b.pending)
	}
	select {
	case got := <-answer:
		t.Fatalf("the line was answered %+v at the drop, want no answer until its next offer is decided", got)
	case got := <-copied:
		t.Fatalf("the copy of the line was answered %+v at the drop, want no answer until the line's next offer is decided", got)
	default:
	}
	b.taking, b.queue = b.queue, nil
	b.decideTaken(line.uuid, JournalEvidenceEcho)
	for b.journalFlight != nil {
		b.journaled(testwait.ReceiveWithin(t, 5*time.Second, "the end of the journal's append", "the journal appends to a file of the test's own", b.journalDone))
	}
	for name, c := range map[string]chan InboxAnswer{"the line": answer, "its copy": copied} {
		select {
		case got := <-c:
			if !got.OK {
				t.Fatalf("%s got %+v at its next offer's take, want taken", name, got)
			}
		default:
			t.Fatalf("%s got no answer at its next offer's take", name)
		}
	}
}

func notJSONLogged(text string) string {
	return fmt.Sprintf("ignoring a line from Claude Code that is not JSON (%d bytes)", len(text))
}

const frozenScript = "script gate:thaw,queued,started,init,echo,assistant,result:self:1,completed"

func lifecycleShown(t *testing.T, held *fakeHeld, clock Clock) *rig {
	t.Helper()
	return lifecycleShownWith(t, clock, func(cfg *Config) { cfg.Held = held })
}

func lifecycleShownWith(t *testing.T, clock Clock, configure func(*Config)) *rig {
	t.Helper()
	r := startRigWith(t, readAhead, clock, configure, "-p", "--session-id", sessionID)
	first := r.dialInbox()
	first.writeLine(marked("first", settledUUID, sendScript))
	r.stepEnds()
	r.takenOnceSynced(first, "first")
	return r
}

func writtenInOrder(t *testing.T, r *rig, uuids ...string) {
	t.Helper()
	recorded, at := r.recorded(), -1
	for _, uuid := range uuids {
		next := strings.Index(recorded, `"uuid":"`+uuid+`"`)
		if writesIn(recorded, uuid) != 1 || next < at {
			t.Fatalf("want the frames %q written once each, in that order:\n%s", uuids, claudeRead(recorded))
		}
		at = next
	}
}

func TestAFrameWithNoStateIsUndecidedAtItsHandOverBound(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	frozen := r.dialInbox()
	frozen.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	g := r.dialInbox()
	g.writeLine(gLine)
	r.logged("Envoy delivery g waits")
	gWaits := clock.time()
	clock.advance(unreadBound - 2*time.Second)
	frozen.noAnswer()
	clock.advance(time.Second)
	frozen.undecidedAnswer("frozen")
	r.reported(held, heldCall{method: "Message", message: "dispatch-frozen", reason: HeldUndecidedInput})
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided})
	r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
	g.undecidedAnswer("g")
	if waited := clock.time() - gWaits; waited > unreadBound {
		t.Fatalf("Send g was reported held %v after its wait began, past %v", waited, unreadBound)
	}
	gUUID := gLine["uuid"].(string)
	r.waitFor("G to go past the frame at its bound", func() bool { return r.writes(gUUID) == 1 })
	hLine, hAttempt := guardedSend(t, "h", "dispatch-h", 3, sendScript)
	h := r.dialInbox()
	h.writeLine(hLine)
	r.logged("Envoy delivery h waits for the next step")
	calls := held.taken()
	if slices.Contains(calls, heldCall{method: "Attempt", attempt: hAttempt, reason: HeldBehindUndecided}) {
		t.Fatalf("Send h was held behind the frame past its bound:\n%s", heldCallsString(calls))
	}
	if slices.Contains(calls, heldCall{method: "Message", message: "dispatch-frozen", reason: HeldBehindUndecided}) {
		t.Fatalf("the undecided input was reported waiting behind itself:\n%s", heldCallsString(calls))
	}
	if strings.Contains(r.log.String(), "Envoy delivery h waits behind an input Claude Code has not decided") {
		t.Fatalf("Send h waited behind the frame past its bound; the bridge logged:\n%s", r.log)
	}
	receipts := r.receiptsReading("receipts")
	untoldLine(t, r, receipts, "frozen", dispatchUUID)
	r.release("thaw")
	r.takenByEchoOrRow("frozen")
	r.stepEnds()
	hUUID := hLine["uuid"].(string)
	settledOnce(receipts, JournalAttempt{ID: "frozen", UUID: dispatchUUID}, JournalAttempt{ID: "g", UUID: gUUID}, JournalAttempt{ID: "h", UUID: hUUID})
	frozen.noAnswer()
	g.noAnswer()
	if got := h.answer(); got != (InboxAnswer{ID: "h", OK: true}) && (got.ID != "h" || got.OK || got.Code != codeTakeUnrecorded) {
		t.Fatalf("Send h got %+v, want the answer of a line handed over as its own step: taken, or %s before its settled line", got, codeTakeUnrecorded)
	}
	h.noAnswer()
	writtenInOrder(t, r, dispatchUUID, gUUID, hUUID)
}

func TestA730SendBehindAFrameWithNoStateReachesTheBridge(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
	chain := r.dialInbox()
	chain.writeLine(releasedSendLine(releasedCardMessage, quietScript))
	r.waitFor("Claude Code to read F", func() bool { return r.writes(releasedCardMessage) == 1 })
	sends := []struct {
		message, body string
		accepted      time.Duration
	}{{message: releasedLaterMessage, body: "say the later Send"}, {message: releasedThirdMessage, body: "say the third Send"}}
	for i := range sends {
		clock.advance(time.Second)
		sends[i].accepted = clock.time()
	}
	chain.noAnswer()
	r.release("ends")
	r.logged("Envoy delivery " + releasedCardMessage + " is undecided")
	chain.plainlyRefused(releasedCardMessage)
	r.reported(held, heldCall{method: "Message", message: releasedCardMessage, reason: HeldUndecidedInput})
	for _, send := range sends {
		chain.writeLine(releasedSendLine(send.message, send.body))
		r.logged("Envoy delivery " + send.message + " waits behind an input Claude Code has not decided")
		r.reported(held, heldCall{method: "Message", message: send.message, reason: HeldBehindUndecided})
		if waited := clock.time() - send.accepted; waited > unreadBound {
			t.Fatalf("Send %s was reported held %v after 7.3.0 accepted it, past %v", send.message, waited, unreadBound)
		}
		chain.plainlyRefused(send.message)
		frame, err := userLine(send.body, nil, send.message)
		if err != nil {
			t.Fatal(err)
		}
		if record := r.journalHolds(JournalHeld, send.message); record == nil || !bytes.Equal(record.Line, frame) {
			t.Fatalf("the journal holds %+v of Send %s, want its exact frame saved before its line was refused", record, send.message)
		}
		if strings.Contains(r.log.String(), "Envoy delivery "+send.message+" waits for the next step") {
			t.Fatalf("Send %s waited for the next step of a frame Claude Code never started; the bridge logged:\n%s", send.message, r.log)
		}
	}
	calls := r.reported(held, heldCall{method: "Session", count: 3, reason: HeldBehindUndecided})
	if slices.Contains(calls, heldCall{method: "Message", message: releasedCardMessage, reason: HeldBehindUndecided}) {
		t.Fatalf("7.3.0's undecided input was reported waiting behind itself:\n%s", heldCallsString(calls))
	}
	r.release("thaw")
	r.takenByEchoOrRow(releasedCardMessage)
	r.stepEnds()
	for _, message := range []string{releasedCardMessage, releasedLaterMessage, releasedThirdMessage} {
		r.reported(held, heldCall{method: "Message", message: message, reason: HeldNone})
		if refused := r.journalHolds(JournalRefused, message); refused != nil {
			t.Fatalf("a refusal of Send %s's line counted toward its give-up: %+v", message, refused)
		}
	}
	r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
	writtenInOrder(t, r, releasedCardMessage, releasedLaterMessage, releasedThirdMessage)
	for _, send := range sends {
		if !strings.Contains(r.recorded(), releasedFrame(t, send.body, send.message)) {
			t.Fatalf("Claude Code did not read Send %s's exact frame:\n%s", send.message, claudeRead(r.recorded()))
		}
	}
}

func TestAStartedFrameIsARunningTurnWithNoBound(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	running := r.dialInbox()
	running.writeLine(marked("running", dispatchUUID, "script queued,started,init,line:started,gate:thaw,echo,assistant,result:self:1,completed"))
	r.logged(notJSONLogged("started"))
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	g := r.dialInbox()
	g.writeLine(gLine)
	r.logged("Envoy delivery g waits for the next step")
	clock.advance(10 * unreadBound)
	running.noAnswer()
	g.noAnswer()
	if strings.Contains(r.log.String(), "Envoy delivery running is undecided") ||
		slices.Contains(held.taken(), heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided}) {
		t.Fatalf("a running turn was bounded; the bridge logged:\n%s\nthe reporter took:\n%s", r.log, heldCallsString(held.taken()))
	}
	r.release("thaw")
	r.takenOnceSynced(running, "running")
	r.takenOnceSynced(g, "g")
	r.stepEnds()
	writtenInOrder(t, r, dispatchUUID, gLine["uuid"].(string))
}

func TestAQueuedFramesBoundStartsWhenItsQueuedOnlyWaitStarts(t *testing.T) {
	t.Run("no turn running", func(t *testing.T) {
		clock := &advanceClock{}
		r := lifecycleShown(t, &fakeHeld{}, clock)
		queued := r.dialInbox()
		queued.writeLine(marked("queued", dispatchUUID, "script gate:queue,queued,line:queued,gate:thaw,started,init,echo,assistant,result:self:1,completed"))
		r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
		handed := clock.time()
		clock.advance(10 * time.Second)
		r.release("queue")
		r.logged(notJSONLogged("queued"))
		queuedAt := clock.time()
		clock.advance(handed + unreadBound - clock.time())
		queued.noAnswer()
		clock.advance(queuedAt + unreadBound - time.Second - clock.time())
		queued.noAnswer()
		clock.advance(time.Second)
		queued.undecidedAnswer("queued")
		r.release("thaw")
		r.takenByEchoOrRow("queued")
		r.stepEnds()
	})
	t.Run("behind a turn of Claude Code's own", func(t *testing.T) {
		clock := &advanceClock{}
		r := lifecycleShown(t, &fakeHeld{}, clock)
		queued := r.dialInbox()
		queued.writeLine(marked("queued", dispatchUUID, "script queued,init,line:background,gate:background,assistant,result:none:1,gate:thaw,started,init,echo,assistant,result:self:1,completed"))
		r.logged(notJSONLogged("background"))
		clock.advance(10 * unreadBound)
		queued.noAnswer()
		r.release("background")
		r.anotherTurnsResult()
		clock.advance(unreadBound - time.Second)
		queued.noAnswer()
		clock.advance(time.Second)
		queued.undecidedAnswer("queued")
		r.release("thaw")
		r.takenByEchoOrRow("queued")
		r.expect("agent_end", nil)
	})
	t.Run("behind a command block", func(t *testing.T) {
		clock := &advanceClock{}
		r := lifecycleShown(t, &fakeHeld{}, clock)
		queued := r.dialInbox()
		queued.writeLine(marked("queued", dispatchUUID, "script queued,command:started,init,line:command,gate:command,assistant,result:none:0,command:completed,line:ended,gate:thaw,started,init,echo,assistant,result:self:1,completed"))
		r.logged(notJSONLogged("command"))
		clock.advance(10 * unreadBound)
		queued.noAnswer()
		r.release("command")
		r.logged(notJSONLogged("ended"))
		clock.advance(unreadBound - time.Second)
		queued.noAnswer()
		clock.advance(time.Second)
		queued.undecidedAnswer("queued")
		r.release("thaw")
		r.takenByEchoOrRow("queued")
		r.stepEnds()
	})
}

func TestAFirstFrameWithNoStateIsUndecidedAtItsHandOverBound(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := startRigWith(t, readAhead, clock, func(cfg *Config) { cfg.Held = held }, "-p", "--session-id", sessionID)
	frozen := r.dialInbox()
	frozen.writeLine(marked("frozen", dispatchUUID, frozenScript))
	r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	g := r.dialInbox()
	g.writeLine(gLine)
	r.logged("Envoy delivery g waits")
	gWaits := clock.time()
	clock.advance(unreadBound - 2*time.Second)
	frozen.noAnswer()
	clock.advance(time.Second)
	frozen.undecidedAnswer("frozen")
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided})
	g.undecidedAnswer("g")
	if waited := clock.time() - gWaits; waited > unreadBound {
		t.Fatalf("Send g was reported held %v after its wait began, past %v", waited, unreadBound)
	}
	receipts := r.receiptClient("receipts")
	r.release("thaw")
	r.takenByEchoOrRow("frozen")
	r.stepEnds()
	gUUID := gLine["uuid"].(string)
	want := map[JournalAttempt]bool{{ID: "frozen", UUID: dispatchUUID}: true, {ID: "g", UUID: gUUID}: true}
	for range 2 {
		var got receiptLine
		receipts.readLine(&got)
		if a := (JournalAttempt{ID: got.ID, UUID: got.UUID}); got.Kind != JournalAckSettled || got.Count != 0 || !want[a] {
			t.Fatalf("receipt = %+v, want one settled line each of %v", got, want)
		}
		delete(want, JournalAttempt{ID: got.ID, UUID: got.UUID})
	}
	receipts.noAnswer()
	frozen.noAnswer()
	g.noAnswer()
	writtenInOrder(t, r, dispatchUUID, gUUID)
}

func TestAFrameOfAClaudeCodeWithNoLifecycleStatesHasItsHandOverBound(t *testing.T) {
	start := func(t *testing.T, clock Clock) *rig {
		t.Helper()
		return startRigWith(t, slices.Concat(noLifecycle, readAhead), clock, func(cfg *Config) { answerVersion(t, cfg, preLifecycleVersion) },
			"-p", "--session-id", sessionID)
	}
	t.Run("echoed within the bound", func(t *testing.T) {
		clock := &advanceClock{}
		r := start(t, clock)
		inbox := r.dialInbox()
		inbox.writeLine(marked("send", dispatchUUID, "say taken"))
		r.stepEnds()
		r.takenOnceSynced(inbox, "send")
		clock.advance(4 * unreadBound)
		inbox.noAnswer()
		r.quiet()
		if r.journalHolds(JournalUndecided, dispatchUUID) != nil {
			t.Fatal("the echoed frame was marked undecided")
		}
		if n := r.writes(dispatchUUID); n != 1 {
			t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
		}
	})
	for _, row := range []struct {
		name, steps string
		taken       bool
	}{
		{name: "its row at its step's end", steps: "init,row,assistant,result:none:1", taken: true},
		{name: "no row", steps: "init,assistant,result:none:1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &advanceClock{}
			r := start(t, clock)
			reads := func() int { return strings.Count(r.log.String(), "bytes of the native transcript in") }
			inbox := r.dialInbox()
			line := marked("send", dispatchUUID, "script gate:thaw,"+row.steps)
			inbox.writeLine(line)
			r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
			clock.advance(unreadBound - time.Second)
			inbox.noAnswer()
			clock.advance(time.Second)
			inbox.undecidedAnswer("send")
			r.waitFor("the read the undecided mark starts to end", func() bool { return reads() >= 2 })
			receipts := r.receiptsReading("receipts")
			untoldLine(t, r, receipts, "send", dispatchUUID)
			r.release("thaw")
			r.stepEnds()
			r.stepEnds()
			before := reads()
			clock.advance(rereadDelay)
			r.waitFor("a read after Claude Code's turn to end", func() bool { return reads() > before })
			if row.taken {
				settledOnce(receipts, JournalAttempt{ID: "send", UUID: dispatchUUID})
				inbox.noAnswer()
			} else {
				inbox.noAnswer()
				receipts.noAnswer()
				inbox.writeLine(line)
				inbox.undecidedAnswer("send")
				later := r.dialInbox()
				later.writeLine(marked("later", exactUUID, "say the later one"))
				r.waitFor("the later Send to go past the undecided frame", func() bool { return r.writes(exactUUID) == 1 })
				if got := later.answer(); got != (InboxAnswer{ID: "later", OK: true}) && (got.ID != "later" || got.OK || got.Code != codeTakeUnrecorded) {
					t.Fatalf("the later Send got %+v, want taken, or %s before its settled line", got, codeTakeUnrecorded)
				}
				settledOnce(receipts, JournalAttempt{ID: "later", UUID: exactUUID})
			}
			wantTakes := 0
			if row.taken {
				wantTakes = 1
			}
			takes := slices.DeleteFunc(r.journalOf(JournalTake), func(take JournalRecord) bool { return take.UUID != dispatchUUID })
			if len(takes) != wantTakes || wantTakes == 1 && takes[0].Evidence != JournalEvidenceRow {
				t.Fatalf("the journal holds the takes %+v of the frame, want %d, by its row", takes, wantTakes)
			}
			if r.journalHolds(JournalRefused, dispatchUUID) != nil {
				t.Fatal("the frame was answered not taken")
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

func TestAnUnknownClaudeCodeEndsAStepItNeverStartedAtTheFramesBound(t *testing.T) {
	for _, row := range []struct {
		name, version, endedBy string
	}{
		{name: "an unknown version", version: "garbage", endedBy: "Claude Code's version is unknown and it reported no state of any input"},
		{name: "a listed version", version: fakeClaudeVersion, endedBy: "is undecided " + unreadBound.String() + " from its hand-over: later frames go past it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &advanceClock{}
			r := startRigWith(t, slices.Concat(noLifecycle, readAhead), clock, func(cfg *Config) { answerVersion(t, cfg, row.version) },
				"-p", "--session-id", sessionID)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "script init,assistant,result:none:1"))
			r.anotherTurnsResult()
			clock.advance(unreadBound - time.Second)
			inbox.noAnswer()
			r.quiet()
			clock.advance(time.Second)
			inbox.undecidedAnswer("send")
			r.expect("agent_end", nil)
			r.logged(row.endedBy)
		})
	}
}

func TestAnEchoTakesAFrameOnlyAfterItsStartedRowWhereClaudeCodeWritesLifecycleRows(t *testing.T) {
	for _, row := range []struct {
		name, script        string
		version             string
		preLifecycle, taken bool
		held, frozen        string
	}{
		{name: "an echo with no started row, as Claude Code answers a UUID it already read", script: "echo:lost,line:echoed"},
		{name: "an echo with no started row after the first lifecycle row of a Claude Code whose version probe failed", script: "echo:lost,line:echoed", version: "garbage"},
		{name: "an echo after its started row", script: "queued,started,init,echo:lost,line:echoed,gate:result,assistant,completed,result:self:1", taken: true, held: "result"},
		{name: "an echo of an undecided frame after its started row", script: "gate:thaw,queued,started,init,echo:lost,line:echoed,gate:result,assistant,completed,result:self:1",
			taken: true, held: "result", frozen: "thaw"},
		{name: "an echo alone below the first release that writes lifecycle rows", script: "echo,line:echoed", preLifecycle: true, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			var r *rig
			switch {
			case row.preLifecycle:
				r = startRigWith(t, slices.Concat(noLifecycle, readAhead), clock, func(cfg *Config) { answerVersion(t, cfg, preLifecycleVersion) },
					"-p", "--session-id", sessionID)
			case row.version != "":
				r = lifecycleShownWith(t, clock, func(cfg *Config) { answerVersion(t, cfg, row.version) })
				r.logged("the Claude Code version is unknown")
			default:
				r = lifecycleShownWith(t, clock, nil)
			}
			inbox := r.dialInbox()
			if row.held != "" {
				inbox.writeLine(InboxDelivery{ID: "send", UUID: dispatchUUID, Content: "script " + row.script})
			} else {
				inbox.writeLine(marked("send", dispatchUUID, "script "+row.script))
			}
			if row.frozen != "" {
				r.waitFor("Claude Code to read the frame", func() bool { return r.writes(dispatchUUID) == 1 })
				clock.raise(unreadBound)
				r.logged("Envoy delivery send is undecided")
				r.release(row.frozen)
			}
			r.logged(notJSONLogged("echoed"))
			if row.taken {
				if !strings.Contains(r.log.String(), "Envoy delivery send is taken: its echo") {
					t.Fatalf("the echo, the only evidence of the frame the bridge acts on, took nothing; the bridge logged:\n%s", r.log)
				}
				if row.held == "" {
					r.takenOnceSynced(inbox, "send")
				} else if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
					t.Fatalf("the agent's message got %+v, want taken", got)
				}
				if record := r.journalHolds(JournalTake, dispatchUUID); record == nil || record.Evidence != JournalEvidenceEcho {
					t.Fatalf("take record %+v, want the echo's", record)
				}
				if row.held != "" {
					r.release(row.held)
					r.stepEnds()
				}
			} else {
				inbox.noAnswer()
				clock.raise(unreadBound)
				inbox.undecidedAnswer("send")
				if record := r.journalHolds(JournalTake, dispatchUUID); record != nil {
					t.Fatalf("the journal holds the take %+v of a frame Claude Code skipped", record)
				}
			}
			if n := r.writes(dispatchUUID); n != 1 {
				t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
			}
		})
	}
}

func TestALineOfAFrameClaudeCodeRanIsHeldNotWrittenToItAgain(t *testing.T) {
	b, journal := identityWriter(t)
	settle := func() {
		for b.journalFlight != nil {
			settleJournal(t, b)
		}
	}
	first, second := make(chan InboxAnswer, 1), make(chan InboxAnswer, 1)
	send := delivery{id: "send", uuid: dispatchUUID, content: "words", answer: first}
	deliverReconciled(t, b, send)
	settle()
	identityStart(b, dispatchUUID)
	identityEcho(b, dispatchUUID)
	settle()
	identityAnswer(t, first, true)
	identityOwnResult(b, dispatchUUID)
	identityRow(b, dispatchUUID, "completed")
	settle()
	send.answer = second
	b.queue = append(b.queue, send)
	b.startQueued()
	settle()
	if n := linesUnder(b, dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the Send's line %d times, want once", n)
	}
	if len(b.queue) != 0 || !slices.ContainsFunc(b.undecided, func(d delivery) bool { return d.uuid == dispatchUUID }) {
		t.Fatalf("the Send that came back is not held undecided: queue %+v, undecided %+v", b.queue, b.undecided)
	}
	identityEcho(b, dispatchUUID)
	identityPending(t, second)
	if b.journalFlight != nil || len(b.journalOps) > 0 || !slices.ContainsFunc(b.undecided, func(d delivery) bool { return d.uuid == dispatchUUID }) {
		t.Fatalf("an echo with no started row decided the held Send: undecided %+v, journal ops %d", b.undecided, len(b.journalOps))
	}
	takes := 0
	for _, record := range journal.Records() {
		if record.Kind == JournalTake && record.UUID == dispatchUUID {
			takes++
		}
	}
	if takes != 1 {
		t.Fatalf("the journal holds %d takes of the Send, want the first write's alone", takes)
	}
}

func identityWriter(t *testing.T) (*bridge, *Journal) {
	t.Helper()
	b := &bridge{cfg: nativeFixture(t, ""), log: log.New(io.Discard, "", 0), offered: map[string]struct{}{},
		claimed: map[string]struct{}{}, claudeVersion: fakeClaudeVersion}
	b.cfg.Clock = &stopClock{}
	b.toClaude, b.toShim = &output{writing: true}, &output{writing: true}
	b.frames = shimwire.NewWriter(&b.encoded)
	return b, withTestJournal(t, b)
}

func linesUnder(b *bridge, uuid string) int {
	n := 0
	for _, line := range b.toClaude.pending {
		if bytes.Contains(line.data, []byte(`"uuid":"`+uuid+`"`)) {
			n++
		}
	}
	return n
}

func TestARedeliveryOfASendAStopEndedUnechoedIsHeldUndecided(t *testing.T) {
	b, _ := identityWriter(t)
	settle := func() {
		for b.journalFlight != nil {
			settleJournal(t, b)
		}
	}
	first := make(chan InboxAnswer, 1)
	send := delivery{id: "send", uuid: dispatchUUID, message: "dispatch-send", content: "words", receipts: true, mark: true, answer: first}
	deliverReconciled(t, b, send)
	settle()
	p := &turnStop{requests: []stopRequest{{id: "stop", turn: "turn", answer: make(chan InboxAnswer, 1)}}, before: 1, taking: b.taking}
	b.taking = nil
	b.settleStop(p)
	settle()
	select {
	case got := <-first:
		if got.OK || got.Code != codeUndecided {
			t.Fatalf("the Send got %+v, want undecided: nothing shows Claude Code dropped its line", got)
		}
	default:
		t.Fatal("the Send has no answer once the journal holds its undecided mark, want undecided")
	}
	again := make(chan InboxAnswer, 1)
	send.answer = again
	n := make(chan InboxAnswer, 1)
	b.queue = append(b.queue, send, delivery{id: "n", uuid: cancelN, message: "dispatch-n", content: "words", receipts: true, mark: true, answer: n})
	b.startQueued()
	settle()
	select {
	case got := <-again:
		if got.OK || got.Code != codeUndecided {
			t.Fatalf("the redelivery got %+v, want undecided", got)
		}
	default:
		t.Fatalf("the redelivery has no answer once the journal holds what it recorded, want undecided; announcing %+v, queue %+v", b.rehanding, b.queue)
	}
	if h := b.handed[dispatchUUID]; h == nil || !h.undecided || !b.framesHold() || b.rehanding != nil {
		t.Fatalf("the redelivery is not held undecided as its line's frame: handed %+v, announcing %+v", h, b.rehanding)
	}
	if linesUnder(b, dispatchUUID) != 1 || linesUnder(b, cancelN) != 0 {
		t.Fatalf("the bridge wrote the Send %d times, want once, and N %d times, want never", linesUnder(b, dispatchUUID), linesUnder(b, cancelN))
	}
}

func TestAnOwnedLineClaudeCodeDidNotTakeIsHeldNotWrittenAgain(t *testing.T) {
	b, _ := identityWriter(t)
	settle := func() {
		for b.journalFlight != nil {
			settleJournal(t, b)
		}
	}
	owned := delivery{id: releasedCardMessage, uuid: releasedCardMessage, message: releasedCardMessage, content: "say it", derived: true, answer: make(chan InboxAnswer, 1)}
	deliverReconciled(t, b, owned)
	settle()
	b.taking = nil
	owned.answer, owned.owned = nil, true
	b.answerNotTaken(owned, "")
	settle()
	g := delivery{id: "dispatch-g", uuid: heldTag("dispatch-g"), message: "dispatch-g", content: "say G", derived: true, answer: make(chan InboxAnswer, 1)}
	b.queue = append(b.queue, g)
	b.startQueued()
	settle()
	if !slices.ContainsFunc(b.undecided, func(d delivery) bool { return d.uuid == owned.uuid && d.owned }) {
		t.Fatalf("the owned Send is not held undecided: queue %+v, undecided %+v", b.queue, b.undecided)
	}
	if h := b.handed[owned.uuid]; h == nil || !h.undecided || !b.framesHold() {
		t.Fatalf("the owned Send's frame is not undecided again: handed %+v", h)
	}
	if linesUnder(b, owned.uuid) != 1 || linesUnder(b, g.uuid) != 0 {
		t.Fatalf("the bridge wrote the owned Send %d times, want once, and G %d times, want never", linesUnder(b, owned.uuid), linesUnder(b, g.uuid))
	}
}

func TestAnOlderCardHeldWhileItsLineMayRunIsReportedUnderItsMessage(t *testing.T) {
	b, _ := identityWriter(t)
	held := &fakeHeld{}
	b.cfg.Held = held
	b.native = map[string]struct{}{}
	card := delivery{id: releasedCardEvent, uuid: heldTag(releasedCardEvent), derived: true, content: releasedCard(releasedCardEvent, releasedCardMessage, "words")}
	b.wrote = map[string]struct{}{card.uuid: {}}
	answer, copied := make(chan InboxAnswer, 1), make(chan InboxAnswer, 1)
	first := card
	first.answer = answer
	b.queue = append(b.queue, first)
	b.announceRehand()
	for b.journalFlight != nil {
		settleJournal(t, b)
	}
	if !slices.ContainsFunc(b.undecided, func(d delivery) bool { return d.uuid == card.uuid && d.owned && d.message == releasedCardMessage }) {
		t.Fatalf("the card is not held undecided as its Send's own: undecided %+v", b.undecided)
	}
	hold := heldCall{method: "Message", message: releasedCardMessage, reason: HeldUndecidedInput}
	if !slices.Contains(held.taken(), hold) {
		t.Fatalf("the card's hold reached Dispatch as %s, want %+v", heldCallsString(held.taken()), hold)
	}
	again := card
	again.answer = copied
	if !b.answeredNatively(again, b.queue, false) {
		t.Fatal("the card's copy is not answered from the held frame")
	}
	for name, ch := range map[string]chan InboxAnswer{"the card": answer, "its copy": copied} {
		select {
		case got := <-ch:
			if got.OK || got.Error != errHeldLine.Error() {
				t.Fatalf("%s got %+v, want refused plainly while held", name, got)
			}
		default:
			t.Fatalf("%s has no answer, so its client writes none of its later deliveries", name)
		}
	}
	if linesUnder(b, card.uuid) != 0 {
		t.Fatalf("the bridge wrote the held card %d times, want never", linesUnder(b, card.uuid))
	}
}

func TestAStopWhileAFrameWithNoStateIsUndecidedGivesBackTheSendSavedBehindIt(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
	w := r.idleWatch()
	frozen := r.dialInbox()
	turn := quietFrame(t, r, w, frozen, "frozen", dispatchUUID, quietScript)
	clock.advance(time.Second)
	gLine, gAttempt := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	g := r.dialInbox()
	g.writeLine(gLine)
	r.logged("Envoy delivery g waits behind an input Claude Code has not decided")
	r.reported(held, heldCall{method: "Attempt", attempt: gAttempt, reason: HeldBehindUndecided})
	g.undecidedAnswer("g")
	gUUID := gLine["uuid"].(string)
	stop := r.requestStop("stop", turn)
	r.waitFor("Claude Code to read the stop's cancel", func() bool { return strings.Contains(r.recorded(), "cancel_async_message") })
	if r.journalHolds(JournalWithdrawn, gUUID) == nil {
		t.Fatalf("the stop sent its cancel before G's withdrawal was durable:\n%+v", r.journal())
	}
	clock.advance(stopBound)
	stop.stopAnswer("stop", "not_taken")
	r.waitFor("G given back", func() bool { return r.journalHolds(JournalReleased, gUUID) != nil })
	receipts := r.receiptClient("receipts")
	r.release("thaw")
	r.takenByEchoOrRow("frozen")
	receipts.receipt(JournalAckSettled, "frozen", dispatchUUID, 0)
	r.waitFor("Claude Code to read G once", func() bool { return r.writes(gUUID) == 1 })
	if r.journalHolds(JournalRefused, gUUID) != nil {
		t.Fatalf("a stop that did not take refused G:\n%+v", r.journal())
	}
}

const agentUUID = "66666666-6666-4666-8666-666666666666"

func (c *inboxClient) answeredUndecidedWithin(id string) {
	c.t.Helper()
	got, ok := c.answerWithin(5 * time.Second)
	if !ok {
		c.t.Fatalf("delivery %s got no answer, so its client writes none of its later lines", id)
	}
	if got.ID != id || got.OK || got.Code != codeUndecided {
		c.t.Fatalf("delivery %s was answered %+v, want held undecided", id, got)
	}
}

type frozenChain struct {
	r                  *rig
	chain              *inboxClient
	turn               string
	g, h               map[string]any
	a                  InboxDelivery
	gAttempt, hAttempt HeldAttempt
}

func heldBehindFrozen(t *testing.T, held *fakeHeld, clock *advanceClock, files *journalFiles) *frozenChain {
	t.Helper()
	c := chainBehindFrozen(t, held, clock, files)
	c.r.reported(held, heldCall{method: "Session", count: 4, reason: HeldBehindUndecided})
	return c
}

func chainBehindFrozen(t *testing.T, held *fakeHeld, clock *advanceClock, files *journalFiles) *frozenChain {
	t.Helper()
	c := &frozenChain{r: quietRig(t, clock, func(cfg *Config) {
		cfg.Held = held
		if files != nil {
			cfg.journalFile = files.open
		}
	})}
	w := c.r.idleWatch()
	c.chain = c.r.dialInbox()
	c.chain.writeLine(marked("frozen", dispatchUUID, quietScript))
	w.turnState("watch", true)
	c.r.waitFor("Claude Code to read the frame", func() bool { return c.r.writes(dispatchUUID) == 1 })
	clock.advance(time.Second)
	gAccepted := clock.time()
	clock.advance(3 * time.Second)
	hAccepted := clock.time()
	c.chain.noAnswer()
	c.r.release("ends")
	c.chain.undecidedAnswer("frozen")
	w.turnState("watch", false)
	c.turn = w.turnState("watch", true)
	c.g, c.gAttempt = guardedSend(t, "g", "dispatch-g", 2, sendScript)
	c.a = InboxDelivery{ID: "a", UUID: agentUUID, Content: sendScript, TakeReceipts: true}
	c.h, c.hAttempt = guardedSend(t, "h", "dispatch-h", 3, sendScript)
	for _, line := range []struct {
		v                 any
		id, uuid, content string
		attempt           *HeldAttempt
		accepted          time.Duration
	}{
		{v: c.g, id: "g", uuid: c.g["uuid"].(string), content: sendScript, attempt: &c.gAttempt, accepted: gAccepted},
		{v: c.a, id: "a", uuid: agentUUID, content: sendScript},
		{v: c.h, id: "h", uuid: c.h["uuid"].(string), content: sendScript, attempt: &c.hAttempt, accepted: hAccepted},
	} {
		c.chain.writeLine(line.v)
		c.r.logged("Envoy delivery " + line.id + " waits behind an input Claude Code has not decided")
		c.chain.answeredUndecidedWithin(line.id)
		if line.attempt != nil {
			c.r.reported(held, heldCall{method: "Attempt", attempt: *line.attempt, reason: HeldBehindUndecided})
			if waited := clock.time() - line.accepted; waited > unreadBound {
				t.Fatalf("Send %s was reported held %v after its client accepted it, past %v", line.id, waited, unreadBound)
			}
		}
		frame, err := userLine(line.content, nil, line.uuid)
		if err != nil {
			t.Fatal(err)
		}
		if record := c.r.journalHolds(JournalHeld, line.uuid); record == nil || !bytes.Equal(record.Line, frame) || !record.ReceiptRequired {
			t.Fatalf("the journal holds %+v of delivery %s, want its exact frame saved, marked, before its answer", record, line.id)
		}
		if c.r.journalHolds(JournalUndecided, line.uuid) == nil {
			t.Fatalf("delivery %s was answered undecided with no undecided mark", line.id)
		}
	}
	return c
}

func settledOnce(receipts *inboxClient, attempts ...JournalAttempt) {
	receipts.t.Helper()
	for _, a := range attempts {
		receipts.receipt(JournalAckSettled, a.ID, a.UUID, 0)
	}
	receipts.noAnswer()
}

func TestAMarkedLineBehindAFrameWithNoStateIsAnsweredUndecidedAndHandedOverOnce(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	c := heldBehindFrozen(t, held, clock, nil)
	receipts := c.r.receiptClient("receipts")
	c.r.release("thaw")
	c.r.takenByEchoOrRow("frozen")
	c.r.stepEnds()
	gUUID, hUUID := c.g["uuid"].(string), c.h["uuid"].(string)
	settledOnce(receipts, JournalAttempt{ID: "frozen", UUID: dispatchUUID}, JournalAttempt{ID: "g", UUID: gUUID},
		JournalAttempt{ID: "a", UUID: agentUUID}, JournalAttempt{ID: "h", UUID: hUUID})
	c.chain.noAnswer()
	c.r.reported(held, heldCall{method: "Attempt", attempt: c.gAttempt, reason: HeldNone})
	c.r.reported(held, heldCall{method: "Attempt", attempt: c.hAttempt, reason: HeldNone})
	c.r.reported(held, heldCall{method: "Session", count: 0, reason: HeldNone})
	writtenInOrder(t, c.r, dispatchUUID, gUUID, agentUUID, hUUID)
}

func TestAStopEndsTheHoldOfMarkedSendsHeldBehindAFrameWithNoState(t *testing.T) {
	held, clock, files := &fakeHeld{}, &advanceClock{}, &journalFiles{}
	c := chainBehindFrozen(t, held, clock, files)
	receipts := c.r.receiptClient("receipts")
	gUUID, hUUID := c.g["uuid"].(string), c.h["uuid"].(string)
	files.holdSyncs(t)
	stop := c.r.requestStop("stop", c.turn)
	if pressedWithin(c.r) {
		t.Fatalf("Claude Code read the stop's cancel or interrupt before the withdrawals of G and H were durable:\n%s", claudeRead(c.r.recorded()))
	}
	batch := heldSyncOf(t, c.r, files, JournalWithdrawn, gUUID)
	receipts.noAnswer()
	stop.noAnswer()
	freeHeldSyncs(files)
	batch.free()
	c.r.waitFor("Claude Code to read the stop's cancel", func() bool { return strings.Contains(c.r.recorded(), "cancel_async_message") })
	receipts.noAnswer()
	c.r.release("thaw")
	reason := "withdrawn by a stop of turn " + c.turn
	want := map[JournalAttempt]receiptLine{
		{ID: "frozen", UUID: dispatchUUID}: {Kind: JournalAckSettled, ID: "frozen", UUID: dispatchUUID},
		{ID: "g", UUID: gUUID}:             {Kind: JournalAckRefused, ID: "g", UUID: gUUID, Error: reason, Count: 1, Withdrawn: true},
		{ID: "h", UUID: hUUID}:             {Kind: JournalAckRefused, ID: "h", UUID: hUUID, Error: reason, Count: 1, Withdrawn: true},
	}
	for range len(want) {
		var got receiptLine
		receipts.readLine(&got)
		a := JournalAttempt{ID: got.ID, UUID: got.UUID}
		if w, ok := want[a]; !ok || got != w {
			t.Fatalf("receipt %+v, want one each of %+v", got, want)
		}
		delete(want, a)
	}
	for _, uuid := range []string{gUUID, hUUID} {
		if c.r.journalHolds(JournalWithdrawn, uuid) == nil {
			t.Fatalf("the refused line of %s came with no withdrawn record", uuid)
		}
	}
	stop.stopAnswerNaming("stop", "stopped", "dispatch-g", "dispatch-h")
	receipts.receipt(JournalAckSettled, "a", agentUUID, 0)
	receipts.noAnswer()
	c.chain.writeLine(c.g)
	c.chain.withdrawnAnswer("g")
	if c.r.writes(gUUID)+c.r.writes(hUUID) != 0 {
		t.Fatalf("Claude Code read a withdrawn Send:\n%s", claudeRead(c.r.recorded()))
	}
	writtenInOrder(t, c.r, dispatchUUID, agentUUID)
	for _, ack := range []receiptAck{
		{ID: "frozen", UUID: dispatchUUID, Of: JournalAckSettled},
		{ID: "g", UUID: gUUID, Of: JournalAckRefused, Count: 1},
		{ID: "h", UUID: hUUID, Of: JournalAckRefused, Count: 1},
		{ID: "a", UUID: agentUUID, Of: JournalAckSettled},
	} {
		receipts.writeLine(map[string]any{"kind": "ack", "id": ack.ID, "uuid": ack.UUID, "of": ack.Of, "count": ack.Count})
		c.r.logged("the " + ack.Of + " line of Envoy delivery " + ack.ID + " is acknowledged")
	}
	again := c.r.restarted()
	later := again.receiptClient("receipts")
	again.logged("receipts connection receipts opened")
	later.noAnswer()
	reoffer := again.dialInbox()
	reoffer.writeLine(c.g)
	reoffer.withdrawnAnswer("g")
	reoffer.noAnswer()
	if again.writes(gUUID)+again.writes(hUUID) != 0 {
		t.Fatalf("after the restart Claude Code read a withdrawn Send:\n%s", claudeRead(again.recorded()))
	}
}

func TestARestartHandsMarkedLinesHeldBehindAFrameWithNoStateOverOnce(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	c := heldBehindFrozen(t, held, clock, nil)
	again := c.r.restarted()
	receipts := again.receiptClient("receipts")
	gUUID, hUUID := c.g["uuid"].(string), c.h["uuid"].(string)
	again.waitFor("the held lines to reach Claude Code", func() bool { return again.writes(hUUID) == 1 })
	settledOnce(receipts, JournalAttempt{ID: "g", UUID: gUUID}, JournalAttempt{ID: "a", UUID: agentUUID}, JournalAttempt{ID: "h", UUID: hUUID})
	writtenInOrder(t, again, gUUID, agentUUID, hUUID)
	if n := again.writes(dispatchUUID); n != 0 {
		t.Fatalf("the restart handed the undecided frame over %d times:\n%s", n, claudeRead(again.recorded()))
	}
}

const silentScript = "script line:F-silent"

type passingChain struct {
	f, g        *inboxClient
	gUUID       string
	gAttempt    HeldAttempt
	undecidedAt time.Duration
}

func undecidedBehindSilent(t *testing.T, r *rig, held *fakeHeld, clock *advanceClock, fScript, gScript string) *passingChain {
	t.Helper()
	c := &passingChain{f: r.dialInbox(), g: r.dialInbox()}
	c.f.writeLine(marked("f", dispatchUUID, fScript))
	within(t, r, "Claude Code to read F", func() bool { return r.writes(dispatchUUID) == 1 })
	clock.advance(time.Second)
	var gLine map[string]any
	gLine, c.gAttempt = guardedSend(t, "g", "dispatch-g", 2, gScript)
	c.gUUID = gLine["uuid"].(string)
	c.g.writeLine(gLine)
	within(t, r, "G to wait for F's step", func() bool { return strings.Contains(r.log.String(), "Envoy delivery g waits") })
	clock.advance(unreadBound - time.Second)
	c.f.answeredUndecidedWithin("f")
	c.undecidedAt = clock.time()
	c.g.answeredUndecidedWithin("g")
	behind := heldCall{method: "Attempt", attempt: c.gAttempt, reason: HeldBehindUndecided}
	within(t, r, "G reported held behind F", func() bool { return slices.Contains(held.taken(), behind) })
	return c
}

func notPastYet(t *testing.T, r *rig, gUUID string) {
	t.Helper()
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(gUUID) != 0 }) {
		t.Fatalf("the bridge wrote G within F's pass bound:\n%s", claudeRead(r.recorded()))
	}
}

func loggedWithin(t *testing.T, r *rig, text string) {
	t.Helper()
	within(t, r, "the log line "+strconv.Quote(text), func() bool { return strings.Contains(r.log.String(), text) })
}

func untoldLine(t *testing.T, r *rig, receipts *inboxClient, id, uuid string) {
	t.Helper()
	if line := receipts.lineFor("the transcript_unread line of " + id); line.Kind != JournalAckUnsynced || line.ID != id || line.UUID != uuid || line.Error == "" {
		t.Fatalf("receipts line %+v, want the transcript_unread line of %s/%s with a reason; the bridge logged:\n%s", line, id, uuid, r.log)
	}
}

func TestASendBehindAnInputUndecidedForItsPassBoundGoesPastIt(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	receipts := r.receiptsReading("receipts")
	c := undecidedBehindSilent(t, r, held, clock, silentScript, sendScript)
	within(t, r, "G to go past F at F's pass bound", func() bool { return r.writes(c.gUUID) == 1 })
	if passed := clock.time() - c.undecidedAt; passed != 0 {
		t.Fatalf("G went past F %v after F became undecided at its pass bound, want at once", passed)
	}
	untoldLine(t, r, receipts, "f", dispatchUUID)
	settledUnder(t, r, receipts, "g", "")
	receipts.noAnswer()
	awaiting := heldCall{method: "Attempt", attempt: c.gAttempt, reason: HeldAwaitingTake}
	cleared := heldCall{method: "Attempt", attempt: c.gAttempt, reason: HeldNone}
	within(t, r, "G's take to clear its hold", func() bool { return slices.Contains(held.taken(), cleared) })
	calls := held.taken()
	if i := slices.Index(calls, awaiting); i < 0 || i > slices.Index(calls, cleared) {
		t.Fatalf("G's behind_undecided hold did not end as awaiting_take before its take cleared it:\n%s", heldCallsString(calls))
	}
	if !slices.Contains(calls, heldCall{method: "Message", message: "dispatch-f", reason: HeldUndecidedInput}) ||
		slices.Contains(calls, heldCall{method: "Message", message: "dispatch-f", reason: HeldNone}) {
		t.Fatalf("F's hold as the undecided input did not stay:\n%s", heldCallsString(calls))
	}
	c.f.writeLine(marked("f", dispatchUUID, silentScript))
	c.f.answeredUndecidedWithin("f")
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 1 }) {
		t.Fatalf("the bridge wrote F again:\n%s", claudeRead(r.recorded()))
	}
	if r.journalHolds(JournalTake, dispatchUUID) != nil {
		t.Fatalf("the journal holds a take of F, which no evidence decided:\n%+v", r.journal())
	}
	writtenInOrder(t, r, dispatchUUID, c.gUUID)
}

func TestARestartNeverHandsOverASendThatWentUndecidedPastItsPassBound(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	held, clock, files := &fakeHeld{}, &advanceClock{}, &journalFiles{}
	r := startRigWith(t, append(slices.Clone(readAhead), "ANTHROPIC_BASE_URL="+upstream.URL), clock, func(cfg *Config) {
		cfg.Held, cfg.journalFile = held, files.open
	}, "-p", "--session-id", sessionID)
	first := r.dialInbox()
	first.writeLine(marked("first", settledUUID, sendScript))
	r.stepEnds()
	r.takenOnceSynced(first, "first")
	receipts := r.receiptsReading("receipts")
	c := undecidedBehindSilent(t, r, held, clock, silentScript, "script model,queued,started,init,echo,assistant,completed,result:self:1")
	within(t, r, "G to go past F at F's pass bound", func() bool { return r.writes(c.gUUID) == 1 })
	untoldLine(t, r, receipts, "f", dispatchUUID)
	settledUnder(t, r, receipts, "g", "")
	loggedWithin(t, r, "the settled line of Envoy delivery g is acknowledged")
	if !strings.Contains(r.recorded(), "model 200") {
		t.Fatalf("G's turn made no model call through the capture:\n%s", r.recorded())
	}
	heldAgain := &fakeHeld{}
	restore := restoredFrom(t, r)
	again := r.crashed(files, nil, func(cfg *Config) {
		restore(cfg)
		cfg.Held = heldAgain
	})
	within(t, again, "the restart to leave F undecided", func() bool {
		return strings.Contains(again.log.String(), "the restart leaves attempt "+dispatchUUID+" undecided: the journal holds output, a failed write or a model response of its capture after its handover")
	})
	later := again.receiptsReading("receipts")
	untoldLine(t, again, later, "f", dispatchUUID)
	later.noAnswer()
	offered := again.dialInbox()
	offered.writeLine(marked("f", dispatchUUID, silentScript))
	offered.answeredUndecidedWithin("f")
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return again.writes(dispatchUUID) != 0 }) {
		t.Fatalf("the restart handed F over again:\n%s", claudeRead(again.recorded()))
	}
	for _, kind := range []JournalKind{JournalTake, JournalDecided} {
		if record := again.journalHolds(kind, dispatchUUID); record != nil {
			t.Fatalf("the journal holds %+v of F, which no evidence decided", record)
		}
	}
	within(t, again, "F reported held as the undecided input", func() bool {
		return slices.Contains(heldAgain.taken(), heldCall{method: "Message", message: "dispatch-f", reason: HeldUndecidedInput})
	})
	if slices.Contains(heldAgain.taken(), heldCall{method: "Message", message: "dispatch-f", reason: HeldNone}) {
		t.Fatalf("the restart cleared F's hold:\n%s", heldCallsString(heldAgain.taken()))
	}
}

func TestAnOlderSendBehindAnInputUndecidedForItsPassBoundGoesPastIt(t *testing.T) {
	held, clock := &fakeHeld{withdrawal: func(string, string) WithdrawalRead { return WithdrawalRead{} }}, &advanceClock{}
	r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
	f, g := heldTag(releasedCardMessage), heldTag(releasedLaterMessage)
	chain := r.dialInbox()
	handedAt := clock.time()
	chain.writeLine(releasedSendLine(releasedCardMessage, "script init:self,gate:ends,result:self:0,init,gate:thaw,assistant,result:none:1,gate:f-drop,result:self:0:pc"))
	within(t, r, "Claude Code to read F", func() bool { return r.writes(f) == 1 })
	r.release("ends")
	chain.plainlyRefused(releasedCardMessage)
	chain.writeLine(releasedSendLine(releasedLaterMessage, sendScript))
	chain.plainlyRefused(releasedLaterMessage)
	behind := heldCall{method: "Message", message: releasedLaterMessage, reason: HeldBehindUndecided}
	within(t, r, "G reported held behind F", func() bool { return slices.Contains(held.taken(), behind) })
	r.release("thaw")
	clock.advance(handedAt + unreadBound - time.Second - clock.time())
	notPastYet(t, r, g)
	clock.advance(time.Second)
	within(t, r, "G to go past F at F's pass bound", func() bool { return r.writes(g) == 1 })
	if passed := clock.time() - handedAt; passed != unreadBound {
		t.Fatalf("G went past F %v after F's hand-over, want %v", passed, unreadBound)
	}
	awaiting := heldCall{method: "Message", message: releasedLaterMessage, reason: HeldAwaitingTake}
	within(t, r, "G reported awaiting its take", func() bool { return slices.Contains(held.taken(), awaiting) })
	chain.writeLine(releasedSendLine(releasedCardMessage, "say F must not run again"))
	chain.plainlyRefused(releasedCardMessage)
	r.release("f-drop")
	loggedWithin(t, r, "Envoy delivery "+releasedCardMessage+" is not taken: a prompt_check result names it")
	givenUpOnce(t, held, heldCall{method: "GivenUpReply", message: releasedCardMessage, why: droppedAtPromptCheck})
	if refused := r.journalHolds(JournalRefused, f); refused == nil || refused.Count != 3 || refused.Drop != droppedAtPromptCheck {
		t.Fatalf("the journal holds F's drop as %+v, want the prompt_check drop counted as the third", refused)
	}
	cleared := heldCall{method: "Message", message: releasedLaterMessage, reason: HeldNone}
	within(t, r, "G's take to clear its hold", func() bool { return slices.Contains(held.taken(), cleared) })
	chain.writeLine(releasedSendLine(releasedCardMessage, "say F must not run again"))
	chain.plainlyRefused(releasedCardMessage)
	offeredAgain := "Envoy delivery " + releasedCardMessage + ", whose line is not marked rehand_uuid"
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool {
		return r.writes(f) != 1 || r.writes(g) != 1 || strings.Contains(r.log.String(), offeredAgain)
	}) {
		t.Fatalf("the bridge wrote F %d and G %d times, want once each, or offered F again; the bridge logged:\n%s", r.writes(f), r.writes(g), r.log)
	}
	writtenInOrder(t, r, f, g)
	calls := held.taken()
	if !slices.Contains(calls, heldCall{method: "Message", message: releasedCardMessage, reason: HeldUndecidedInput}) ||
		slices.Contains(calls, heldCall{method: "Message", message: releasedCardMessage, reason: HeldNone}) {
		t.Fatalf("F's hold as the undecided input did not stay:\n%s", heldCallsString(calls))
	}
}

func TestASendBehindAnAgentsMessageOfferedAgainWithNoSignGoesPastItAtItsPassBound(t *testing.T) {
	clock, held := &stopClock{}, &fakeHeld{}
	r := startRigWith(t, noLifecycle, clock, func(cfg *Config) { cfg.Held = held }, "-p", "--session-id", sessionID)
	transcript := r.holdTranscriptIn("held")
	inbox := r.dialInbox()
	message := InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: "dropped say an agent's message"}
	refused := func(what string) {
		t.Helper()
		if got := inbox.lineFor(what); got.ID != "agent" || got.OK || got.Code != "" || !strings.HasPrefix(got.Error, "cannot reconcile this delivery with the native transcript") {
			t.Fatalf("%s is %+v, want the agent's message refused as one the transcript's reads could not reconcile; the bridge logged:\n%s", what, got, r.log)
		}
	}
	inbox.writeLine(message)
	r.readSucceeds(transcript, "", 1)
	r.stepEnds()
	r.readFails(transcript, 1)
	clock.raise(rereadDelay)
	r.readFails(transcript, 2)
	inbox.noAnswer()
	clock.raise(rereadDelay + unreadBound)
	refused("the agent's message's answer at its bound")
	for failed := 3; failed <= 4; failed++ {
		inbox.writeLine(message)
		refused("the answer of the agent's message offered again")
		r.readFails(transcript, failed)
	}
	clock.raise(2*rereadDelay + unreadBound)
	r.readSucceeds(transcript, "", 2)
	loggedWithin(t, r, "Envoy delivery agent is held undecided: the bridge wrote Claude Code a line of it that did not leave Claude Code's queue unrun")
	undecidedAt := clock.time()
	r.readSucceeds(transcript, "", 3)
	receipts := r.receiptClient("receipts")
	nLine, nAttempt := guardedSend(t, "n", "dispatch-n", 2, "<bash-stdout>the person's Send N</bash-stdout>")
	nUUID := nLine["uuid"].(string)
	n := r.dialInbox()
	n.writeLine(nLine)
	within(t, r, "N to wait behind the agent's message", func() bool {
		return strings.Contains(r.log.String(), "Envoy delivery n waits behind an input Claude Code has not decided")
	})
	n.answeredUndecidedWithin("n")
	behind := heldCall{method: "Attempt", attempt: nAttempt, reason: HeldBehindUndecided}
	within(t, r, "N reported held behind the agent's message", func() bool { return slices.Contains(held.taken(), behind) })
	clock.raise(undecidedAt + unreadBound - time.Second)
	r.owedWait(5, readBackoff(5))
	r.readSucceeds(transcript, "", 4)
	notPastYet(t, r, nUUID)
	clock.raise(undecidedAt + unreadBound)
	within(t, r, "N to go past the agent's message at its pass bound", func() bool { return r.writes(nUUID) == 1 })
	r.readSucceeds(transcript, "", 5)
	settledUnder(t, r, receipts, "n", "")
	inbox.writeLine(message)
	inbox.noAnswer()
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 1 }) {
		t.Fatalf("the bridge wrote the agent's message again:\n%s", claudeRead(r.recorded()))
	}
	writtenInOrder(t, r, dispatchUUID, nUUID)
}

func (c *stopClock) time() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func TestEvidenceWithinAnUndecidedInputsPassBoundDecidesItAsWithNoBound(t *testing.T) {
	for _, row := range []struct {
		name, script, kind string
	}{
		{name: "its echo takes it", script: quietScript, kind: JournalAckSettled},
		{name: "a prompt_check result refuses it", script: "script init:self,gate:ends,result:self:0,init,gate:thaw,result:self:0:pc", kind: JournalAckRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, clock := &fakeHeld{}, &advanceClock{}
			r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
			w := r.idleWatch()
			receipts := r.receiptsReading("receipts")
			c := &passingChain{f: r.dialInbox(), g: r.dialInbox()}
			handedAt := clock.time()
			quietFrame(t, r, w, c.f, "f", dispatchUUID, row.script)
			clock.advance(time.Second)
			var gLine map[string]any
			gLine, c.gAttempt = guardedSend(t, "g", "dispatch-g", 2, sendScript)
			c.gUUID = gLine["uuid"].(string)
			c.g.writeLine(gLine)
			c.g.answeredUndecidedWithin("g")
			behind := heldCall{method: "Attempt", attempt: c.gAttempt, reason: HeldBehindUndecided}
			within(t, r, "G reported held behind F", func() bool { return slices.Contains(held.taken(), behind) })
			clock.advance(handedAt + unreadBound - time.Second - clock.time())
			r.release("thaw")
			if line := receipts.lineFor("F's receipts line"); line.Kind != row.kind || line.ID != "f" {
				t.Fatalf("F's receipts line is %+v, want %s; the bridge logged:\n%s", line, row.kind, r.log)
			}
			ack := map[string]any{"kind": "ack", "id": "f", "uuid": dispatchUUID, "of": row.kind}
			if row.kind == JournalAckRefused {
				ack["count"] = 1
			}
			receipts.writeLine(ack)
			within(t, r, "G to run once F is decided", func() bool { return r.writes(c.gUUID) == 1 })
			settledUnder(t, r, receipts, "g", "")
			clock.advance(unreadBound)
			receipts.noAnswer()
			if r.journalHolds(JournalUnsynced, dispatchUUID) != nil {
				t.Fatalf("the bridge recorded F unsynced after evidence decided it:\n%+v", r.journal())
			}
		})
	}
}

func TestASendAStopGaveBackGoesPastAnUndecidedInputAtItsPassBound(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := quietRig(t, clock, func(cfg *Config) { cfg.Held = held })
	w := r.idleWatch()
	receipts := r.receiptsReading("receipts")
	c := &passingChain{f: r.dialInbox(), g: r.dialInbox()}
	handedAt := clock.time()
	turn := quietFrame(t, r, w, c.f, "f", dispatchUUID, quietLostScript)
	clock.advance(time.Second)
	gLine, _ := guardedSend(t, "g", "dispatch-g", 2, sendScript)
	c.gUUID = gLine["uuid"].(string)
	c.g.writeLine(gLine)
	loggedWithin(t, r, "Envoy delivery g waits behind an input Claude Code has not decided")
	c.g.answeredUndecidedWithin("g")
	stop := r.requestStop("stop", turn)
	within(t, r, "Claude Code to read the stop's cancel", func() bool { return strings.Contains(r.recorded(), "cancel_async_message") })
	clock.advance(stopBound)
	stop.stopAnswer("stop", "not_taken")
	within(t, r, "G given back", func() bool { return r.journalHolds(JournalReleased, c.gUUID) != nil })
	notPastYet(t, r, c.gUUID)
	r.release("thaw")
	clock.advance(handedAt + unreadBound - time.Second - clock.time())
	notPastYet(t, r, c.gUUID)
	clock.advance(time.Second)
	within(t, r, "G to go past F at F's pass bound", func() bool { return r.writes(c.gUUID) == 1 })
	untoldLine(t, r, receipts, "f", dispatchUUID)
	settledUnder(t, r, receipts, "g", "")
	writtenInOrder(t, r, dispatchUUID, c.gUUID)
}
