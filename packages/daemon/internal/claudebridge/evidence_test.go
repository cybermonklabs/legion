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

// otherUUID is an input of Claude Code's that no delivery of a test names: a result that lists it
// alone is another turn's.
const otherUUID = "55555555-5555-4555-8555-555555555555"

// commandUUID is the command_uuid of a slash command's block, as testdata/command-block.jsonl
// records one: no frame of a test has it.
const commandUUID = "c3df2f14-5c07-4dea-a67d-286e836370ac"

// playScript plays a turn of the fake's as spec orders it, a comma-separated list of steps about
// msg, the frame it read: queued, started, completed and cancelled are its command_lifecycle
// states; init a system init, and init:self one whose user_message_uuids lists msg's UUID, as
// Claude Code's init of a turn its input began does; echo its re-emission, after its user row in
// the transcript where no step wrote that row yet, as Claude Code writes the row of each input it
// takes, and echo:lost the re-emission alone, as where Claude Code's append of that row failed;
// row its user row in the transcript, written once a turn; fold a queued_command attachment whose
// source_uuid is its UUID, and foldid one whose delivery_id alone is; removed:<reason>[:other] the
// transcript's queue-operation that removes it, or with :other another input, from Claude Code's
// queue with reason, or with none where reason is empty; blocked the system notice of a
// UserPromptSubmit hook's block of msg's prompt at its turn's start, which Claude Code 2.1.310
// and 2.1.311 write before that turn's success result naming msg with num_turns 0;
// assistant an assistant line; tool:<id> an assistant line of response msg_<id> whose one block is
// a tool_use with id and name <id>; gate:<name> waits for the test's release of name; model a model
// call to ANTHROPIC_BASE_URL (modelCall), model:hold one whose answer it leaves unread until
// readmodel; toolmodel:<gate> a tool's process that makes model calls with the environment it
// inherits (startToolModel); flood:<n> n assistant lines of 1 KiB each;
// result:<names>:<turns>[:pc|:pcstop|:stop] a result whose user_message_uuids lists self, other,
// both or empty (an empty list), or carries no list at all (none), with num_turns turns, with :pc
// the prompt_check error of a turn stopped before its prompt was checked, with :pcstop that error
// and the terminal_reason aborted_streaming a Stop's interrupt leaves, and with :stop that
// terminal_reason and the error of a turn the interrupt cut after its check, as Claude Code 2.1.310
// writes each of the last two (TestNativeNamingResultsDistinguishPromptCheck's stop-310 lines);
// line:<text> a line of text that is not JSON, which the bridge only logs (notJSONLogged), so a
// test that reads that log knows the bridge has read every line before it; command:<state> a
// command_lifecycle state of a slash command's block (commandUUID); and rec:<n> writes line n of
// the recorded soak's native.stdout.3.jsonl (soakRecording) as it was recorded.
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
			// The shape of a dropped fold's removal in Claude Code 2.1.310's transcript, and of an
			// absorbed one's.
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
			// tool:<id> names its tool by its id; tool:<id>=<name> names it apart.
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
			// A stop cancels a frame Claude Code has reported no state of before its interrupt; a
			// script that waits for the interrupt answers such a cancel false, and runs on.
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

// heldModel is the body of the model answer a "model:hold" step left unread.
var heldModel io.ReadCloser

// modelCall makes a model call as Claude Code does, to ANTHROPIC_BASE_URL, and records its
// status and body, or with hold records its status alone and leaves the body unread (heldModel).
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

// fakeRecord appends line to the fake's record, as the fake's own lines are.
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

// appendTranscript appends row to fakeTranscript as one whole line.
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

// readAhead is the environment under which the fake records each line the bridge writes when it is
// written, so a test sees a hand-over while the fake's script still runs.
var readAhead = []string{"FAKE_CLAUDE_READ_AHEAD=1"}

// noLifecycle is the environment of a fake that reports no lifecycle state of its inputs, as a
// Claude Code that emits none: the rows that state what a read of the transcript alone
// decides of a handed-over frame run under it.
var noLifecycle = []string{"FAKE_CLAUDE_NO_LIFECYCLE=1"}

// preLifecycleVersion is a Claude Code release that predates command_lifecycle rows, which a rig of
// a fake that reports none (noLifecycle) answers for --version (answerVersion): a result of its
// that names no input is its step's own (anotherTurns).
const preLifecycleVersion = "2.0.0"

// undecidedAnswer is the inbox's answer to a marked line whose frame the evidence left undecided.
func (c *inboxClient) undecidedAnswer(id string) {
	c.t.Helper()
	if got := c.answer(); got.ID != id || got.OK || got.Code != codeUndecided {
		c.t.Fatalf("answer = %+v, want %s answered %s", got, id, codeUndecided)
	}
}

// takenByEchoOrRow waits for the take of id, a frame Claude Code runs, which its echo or its row
// takes, and fails by name on any other evidence. Claude Code writes the frame's row before it
// echoes the frame (playScript's echo, and the fake's own turn), so a read of the transcript that
// ends between the two takes the frame by its row: for a frame the bridge holds undecided, a read
// that frame owes (transcriptEvidence), and for the open step's frame once Claude Code has started
// it, any read (takeSought). The echo then takes nothing. No result that takes the frame comes
// before its echo. TestAnEchoTakesAFrameOnlyAfterItsStartedRowWhereClaudeCodeWritesLifecycleRows
// holds the echo's own take.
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

// soakRecording is lines 32 to 58 of the native.stdout.3.jsonl of a recorded soak of Claude Code
// 2.1.310 (that file's sha256 eac91fc6…): its stdout around attempt ec5de65a, as it wrote it.
// soakFirstLine is the first one's number there.
const (
	soakRecording = "e6-soak-310.jsonl"
	soakFirstLine = 32
)

// soakLine is the recorded inbox line of one of the soak's three Sends (events.jsonl:24,26,28),
// with the fake's script as its content: the echo and the result Claude Code recorded carry the
// recorded words, and the bridge matches them by UUID.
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

// The order a soak recorded on real Claude Code 2.1.310 (attempt ec5de65a): E6_SLOW_SOAK_11 is
// written as the next step of E6_SLOW_SOAK_10's turn while a background task's completion turn is
// due; Claude Code queues it (42), runs that turn (43-45),
// whose result names no input and ends the bridge's step, and takes the Send only after that
// result (46, 48-52). That result decides nothing: the Send is answered once, taken, by its echo,
// never before. The second row has E6_SLOW_SOAK_12 arrive while the Send waits, as it did in the
// recording: it is not written into the queue that still holds the Send, and is taken once after
// it. The control has Claude Code take the Send before the completion turn.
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

// The step ends with no echo, and the delivery is taken by its own row, by a fold
// attachment whose source_uuid is its attempt, or by a result that names it alone with num_turns 1;
// a fold attachment whose delivery_id alone equals its UUID, and a result naming it beside another
// input, take nothing, and the frame is undecided at its bound.
func TestEachKindOfTakeEvidenceAnswersTaken(t *testing.T) {
	for _, row := range []struct {
		name, script string
		taken        bool
	}{
		{name: "its own row", script: "queued,started,init,row,assistant,result:none:1,completed", taken: true},
		{name: "a fold attachment naming its attempt", script: "queued,started,init,fold,assistant,result:none:1,completed", taken: true},
		// Claude Code writes the row of each input it takes; no read finds it before the result.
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

// A result that names the delivery with num_turns 0 and a prompt_check error is answered not
// taken at once, with no read of the transcript to wait for. Claude Code never runs such a frame
// again in the process (0 of 24 repeats), so the line left its queue for good (lastingDrops):
// Envoy's redelivery goes to Claude Code under a row id of the bridge's own and runs once under
// it, then N (leftForGood). A bridge that writes the redelivery again under its own uuid writes a
// line Claude Code skips; one that holds a marked redelivery undecided leaves it unrun; one that
// holds an older plugin's redelivery until the next start leaves N waiting.
func TestAPromptCheckResultAnswersNotTakenAndTheRedeliveryRunsUnderARowOfItsOwn(t *testing.T) {
	leftForGood(t, "script queued,started,init,result:self:0:pc,cancelled", droppedAtPromptCheck)
}

// A UserPromptSubmit hook drops a person's Send from Claude Code's queue, as the transcript records
// it (queue-operation remove, dropped_by_hook), so the Send is answered not taken. Claude Code
// never runs a frame dropped so again in the process (0 of 12 repeats), so Envoy's redelivery goes
// as leftForGood says. A bridge that writes the redelivery again under the Send's own uuid writes a
// line Claude Code skips; one that holds a redelivery undecided leaves it unrun.
func TestARedeliveryOfALineAHookDroppedRunsUnderARowOfItsOwn(t *testing.T) {
	leftForGood(t, "script queued,started,init,removed:dropped_by_hook,completed,assistant,result:other:1", droppedByHook)
}

// A UserPromptSubmit hook that blocks a person's Send at its own turn's start leaves no removal row:
// Claude Code writes the hook's block notice (prompt_submit_outcome blocked_by_hook, the prompt not
// kept) and then a success result naming the Send alone with num_turns 0, and never runs the Send
// later (0 of 18 repeats). That pair answers the Send not taken, and the line left Claude Code's
// queue for good, so Envoy's redelivery goes as leftForGood says. A bridge that reads nothing from
// that pair leaves the Send undecided and its line unanswered.
//
// Where the hook blocks every redelivery too, each is refused not taken, naming the hook's drop,
// under a new row id each time, and the relay gives the frame up at its last failed delivery
// (RELAY_ATTEMPTS_BEFORE_FAILED in packages/contracts/src/dispatch-api-limits.ts, which the
// relay of packages/envoy-client/src/consumer-delivery.ts counts to): the plugin posts the Send's
// error reply that names that drop (reportFailed in
// packages/claude-envoy/src/envoy-channel-server.ts); the transcript holds the hook's block notice
// of each line.
func TestASendAHookBlocksAtItsTurnsStartIsNotTakenAndRunsUnderARowOfItsOwn(t *testing.T) {
	leftForGood(t, "script queued,started,init:self,blocked,result:self:0,completed", droppedByHook)
}

// A success result that names a person's Send alone with num_turns 0 and comes after no hook's
// block notice decides nothing of the Send: a turn may run no model call for another reason. Here
// Claude Code recorded the Send's row and ended the step without its echo, so the read after the
// step takes the Send by its row, answered taken and written once. A bridge that reads num_turns 0
// alone as a hook's block answers it not taken.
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

// leftForGood has a person's Send's line read by Claude Code and, as script plays it, leave Claude
// Code's queue for good with no run, so the line is answered not taken (at once, or undecided and
// then refused on the receipts connection, either naming drop, the lasting drop), and Envoy
// redelivers it. The redelivery goes to Claude Code under a row id of the bridge's own, runs once
// under it, answered taken naming it, and then N, the Send after it, runs:
//   - marked rehand_uuid: the bridge announces the row on the receipts connection and writes
//     nothing under it until the plugin acknowledges it;
//   - an older plugin's line: with no announcement, since such a client acknowledges none.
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

// A fold Claude Code 2.1.310 wrote to its transcript (testdata/fold-attachment.jsonl): its
// queued_command attachment names the folded input by source_uuid, which is the attempt UUID the
// bridge wrote, and that is a take. Its delivery_id is an id of Claude Code's own: an attachment
// whose delivery_id alone equals a delivery's UUID takes nothing.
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

// A queue-operation row, a last-prompt row and a hook's drop line that quote a delivery's
// text, each with that delivery's UUID where the row has one, take nothing.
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

// A frame with a final state and a later result that does not name it is undecided at once,
// in either order, a successful read with no row of it decides nothing, and it is not written
// again on a redelivery. An unmarked line's request stays pending; a marked one is answered
// undecided, as each redelivery of it is.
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

// An undecided frame's bounds: a final state with no result, a result with no state at all, and a
// frame left queued after a result with no turn running, are each undecided only at unreadBound; a
// frame started after the result waits past it.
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

// A frame Claude Code reported started whose result names it alone with no turn, which decides
// nothing, and which then gets no final state at all, is decided at unreadBound from the evidence
// the bridge holds: here none, so it is answered undecided and stays owned, written once. Claude
// Code 2.1.310 writes a turn's result and that input's completed state back to back
// (testdata/e6-soak-310.jsonl, rows 8 and 9), so no outside act on a real Claude Code leaves the
// final state missing after the result; the fake does.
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

// A frame Claude Code still holds queued when another turn's result comes keeps its step open
// (anotherTurnsResult), so a later delivery is not written while it waits; once its own result ends
// that step, the later one is written and answered.
func TestALaterDeliveryWaitsForAFrameStillInClaudeCodesQueue(t *testing.T) {
	r := newRigWithEnv(t, readAhead, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,init,assistant,result:none:1,gate:start,started,init,echo,gate:end,result:self:1,completed"))
	r.anotherTurnsResult()
	// The later delivery is another message's, of a UUID outside the Send's family, which the Send's
	// row would otherwise supersede.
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

// anotherTurnsResult waits for the result of a turn that is not the open step's, which leaves that
// step and its turn open (bridge.go's anotherTurnsResult).
func (r *rig) anotherTurnsResult() {
	r.t.Helper()
	r.expect("agent_start", nil)
	r.logged("another turn's result")
}

// Late evidence decides an undecided frame: a result naming it alone answers it taken, and one
// naming it with a prompt_check error not taken.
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

// The counterpart of a prompt_check result, under lifecycle states: a delivery Claude Code ended
// its step without writing or echoing, whose read after the step succeeds and finds no row, is not
// answered not taken: a write may still be to come. It is undecided at its bound (its final state
// came, and no result named it), owned, and its redelivery joins it and is never written again.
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

// Under lifecycle states, reads of the transcript that keep failing do not refuse a handed-over
// frame at its bound: a person's Send is not answered transcript_unread and an agent's message is
// not kept to be written again. Each is undecided at its bound, owned, and never written again.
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

// frozenAgentPastFailedReads hands over an agent's message that Claude Code reports no state of
// (frozenScript), in an idle session whose transcript held reads at path. Such a line names no
// Dispatch message, so no owed mark of it has the transcript read for it (tellUntold). At its
// bound the frame is undecided, and each read from then fails: the one its undecided mark starts,
// the one its step's end puts off behind that (readStepUndecided), and the read again rereadDelay
// later. It answers the rig, its clock, the inbox the message came on, its line and path.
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
	// The frame's step, which its bound ended, putting a read off behind the mark's.
	r.stepEnds()
	r.readFails(held, 1)
	clock.raise(unreadBound + rereadDelay)
	// A read on the bridge's clock falls due with the read again: the test ends the read one of them
	// starts only once the bridge has taken both, or the other could start a read that no end the
	// test gives ever meets.
	testwait.Holds(time.Second, 5*time.Millisecond, func() bool {
		return strings.Count(r.log.String(), "so the transcript is read again in ") >= 2
	})
	r.readFails(held, 2)
	return r, clock, inbox, line, held
}

// readsRecover ends the reads' failure for good: the held transcript at path becomes a file that
// holds rows, which a read reads at once, with no end from the test to wait for.
func readsRecover(t *testing.T, path, rows string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
}

// An agent's message whose reads failed past its bound, in an idle session, is read for again on
// the bridge's clock, which backs off from 1 s: once the transcript can be read and holds the
// frame's row, the clock's next read, 2 s after the read again, takes the frame from that row,
// and no read before it does. One take, by its row; its line is answered taken, and Claude Code
// was written the frame once. A bridge that reads an undecided frame only at its mark and its
// step's end reads it no more once those reads fail, so the frame stays undecided.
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

// The same frame, where the transcript the reads recover holds no row of it: the clock's next read
// succeeds and decides nothing, since Claude Code may still write the row, and so does each read
// after it, each wait twice the one before, up to unreadBound. The frame stays undecided and
// owned: its line unanswered, its undecided mark standing, a redelivery of it joined to it
// unwritten, and Claude Code written it once.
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

// Under lifecycle states, a Stop is no evidence about the frame whose step it ended. With
// no row, echo, fold or naming result, the frame is neither answered not taken nor withdrawn: it
// is undecided at its bound, owned, and a later delivery is written once Claude Code's final state
// of it came.
func TestAStoppedFrameWithNoEvidenceIsUndecidedNotWithdrawn(t *testing.T) {
	clock := &stopClock{}
	r := startRig(t, readAhead, clock, "-p", "--session-id", sessionID)
	w := r.idleWatch()
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,line:send-started,gate:stopped,result:none:0,cancelled"))
	turn := w.turnState("watch", true)
	r.expect("agent_start", nil)
	// The stop meets the Send's step, not its handover's record, and meets the Send started: a stop
	// the bridge takes before it reads the Send's started row cancels the Send ahead of its
	// interrupt, as a frame Claude Code has not started (unstarted), and this fake, held at its
	// gate, answers no cancel and reads no line past it.
	r.logged(notJSONLogged("send-started"))
	c := r.requestStop("stop", turn)
	r.waitInterrupts(1)
	r.release("stopped")
	r.expect("agent_end", nil)
	if got := c.answer(); got.ID != "stop" || !got.OK {
		t.Fatalf("the stop was answered %+v", got)
	}
	inbox.noAnswer()
	// The clock runs each bound the bridge asked for in turn, a superseded one too: the first
	// read's, the frame's hand-over's, its queued-only wait's, the stop's, its step end's and its
	// final state's.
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

// A fold a UserPromptSubmit hook dropped reports started then completed, with no echo and no
// result naming it, and its transcript records the removal with reason dropped_by_hook and its
// UUID: positive evidence that Claude Code did not take it, read as not taken without waiting for
// a bound. A fold Claude Code absorbed into the running turn is removed too (absorbed_mid_turn), and
// was taken; any other reason, none, or another input's removal decides nothing. An unmarked line
// whose frame stays undecided is owed its answer, so it stays pending.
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

// A Send's own line of claude-envoy 7.3.0 to 10.0.6 the bridge refused while it was undecided, or
// a frame of it a restart handed over once more, is the bridge's own to deliver: that client sends
// no other line of it. Where evidence decides Claude Code did not take it, the bridge queues it to
// hand over once more, each such non-take counting toward its give-up, and gives it up at the
// third. A line its client still waits on, which Claude Code showed no lasting drop of, is
// answered not taken, and nothing else is queued.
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

// The line of claude-envoy 7.3.0 to 10.0.6 of a person's Send that Claude Code dropped for good
// while the line waits for its answer is queued to go to Claude Code once more with that answer
// still owed, and a copy of the line its client sent meanwhile waits for the same offer: the drop
// answers neither, and the take of the new offer answers both taken. A bridge that answers the
// line not taken at the drop has its client send the Send again as a card, which runs as an Envoy
// card rather than as the person's own turn.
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
	// The next offer is handed over, and Claude Code takes it. Each record waits for the append in
	// flight before it, a drop's count among them.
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

// notJSONLogged is the bridge's log of the line a line:<text> step writes (playScript).
func notJSONLogged(text string) string {
	return fmt.Sprintf("ignoring a line from Claude Code that is not JSON (%d bytes)", len(text))
}

// frozenScript is a frame the fake Claude Code reads and then reports nothing of, as a Claude Code
// stopped right after the frame's hand-over does, until the test releases "thaw": it then takes
// the frame in its step, echoing it, and ends that step with a result that names it.
const frozenScript = "script gate:thaw,queued,started,init,echo,assistant,result:self:1,completed"

// lifecycleShown starts a fresh session on clock, reporting held Sends to held, whose Claude Code
// has shown that it reports lifecycle states (lifecycleSeen): it took a first frame and reported
// the states of it.
func lifecycleShown(t *testing.T, held *fakeHeld, clock Clock) *rig {
	t.Helper()
	return lifecycleShownWith(t, clock, func(cfg *Config) { cfg.Held = held })
}

// lifecycleShownWith is lifecycleShown with configure changing the bridge's Config.
func lifecycleShownWith(t *testing.T, clock Clock, configure func(*Config)) *rig {
	t.Helper()
	r := startRigWith(t, readAhead, clock, configure, "-p", "--session-id", sessionID)
	first := r.dialInbox()
	first.writeLine(marked("first", settledUUID, sendScript))
	r.stepEnds()
	r.takenOnceSynced(first, "first")
	return r
}

// writtenInOrder fails t unless the bridge wrote each frame of uuids to Claude Code once, in that
// order.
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

// A frame Claude Code reports nothing of after its hand-over, as a Claude Code stopped right then
// does, is undecided unreadBound after that hand-over, not before: its marked line is answered
// undecided. The person's Send G that came a second after the hand-over is then reported held
// behind_undecided on its own attempt, within unreadBound of its own wait's start, the session's
// count reads the frame and G, and G's marked line is answered undecided. That bound is also the
// frame's pass bound, so later frames go past it then: G goes to Claude Code as the next step, and
// the Send H that comes once the frame is undecided waits only for that step, never behind the
// frame, and is never held behind_undecided. The frame stays owned and undecided, never handed over
// again, and its person is told that whether it arrived cannot be told. Once Claude Code goes on,
// the frame's echo, or its row where a read finds that first, takes it, the bridge has written the
// frame and the two Sends once each, in order, and each take sends one settled line.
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

// claude-envoy 7.3.0 writes a connection's lines one at a time, each once the one before it is
// answered. While its line of a Send F waits on a frame Claude Code reports nothing of after its
// hand-over, the Sends G and H it accepted a second and two seconds after that hand-over wait
// inside 7.3.0, where only the bridge's answer to F lets them out. Claude Code, of unknown version
// and reporting no lifecycle state, ends F's step without echoing or writing it, so the read after
// that step leaves F undecided, before its bound, and F's line is refused plainly (quietScript): G
// and then H reach the bridge, each waits behind F, not for the next step, and each is saved and
// reported held behind_undecided within unreadBound of 7.3.0 accepting it. Once Claude Code goes
// on, F's echo, or its row where a read finds that first, takes it, and the bridge writes G and
// then H once each, from the frames it saved.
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

// A frame Claude Code reports started is a running turn: it has no bound, however long it runs,
// and a Send that comes meanwhile waits for the next step, not behind undecided input. Once the
// frame's echo and result come, it is taken and the Send is written once, after it.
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

// A frame reported queued and nothing more waits for evidence, not on agent work, and its bound
// starts when that queued-only wait starts, not at its hand-over: with no turn running, at its
// queued state, so it is undecided unreadBound after that state; behind a turn Claude Code runs by
// itself (an init while the frame is unstarted), at that turn's result; and behind a slash
// command's block, such as a person's /compact, at the block's closing state. It is not undecided
// while that turn or block runs, however long, and is undecided unreadBound after its end. Its
// late echo, or its row where a read finds that first, still takes it.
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

// A session's first frame, handed over before this Claude Code has reported any lifecycle state,
// has the bound any frame with no state has: Claude Code reporting nothing of it, it is undecided
// unreadBound after its hand-over, not before. A person's Send behind it is reported held
// behind_undecided within unreadBound of its own wait's start, and once Claude Code goes on, the
// frame's echo, or its row where a read finds that first, takes it once and the Send is written
// once, after it.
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
	// Each settled line goes out once its own row is synced (publishReceipts), so the two come in
	// either order: each is checked once, whichever comes first.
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

// A Claude Code that reports no lifecycle state of any input still has each frame's bound from its
// hand-over. A frame it echoes within the bound is taken once and never marked undecided. A frame
// it neither echoes nor starts is undecided at the bound, while its step is still open, and the
// read that mark starts finds no row of it. That bound is also its pass bound: its step ends there,
// later frames go past it, and its person is told that whether it arrived cannot be told
// (transcript_unread). Once Claude Code goes on and ends the turn it then runs as its own, the next
// read of the transcript takes the frame where its row is: one take record and one settled line, no
// other answer, and Claude Code is written the frame once. Where no row is, that read decides
// nothing: absence does not retry an undecided frame, so it is not answered not taken, and its
// redelivery joins it unwritten; a later Send goes past it, as any frame does once the bound has
// passed, and runs.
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
			// The frame's step, which ended at its pass, and the turn Claude Code then runs of its own.
			r.stepEnds()
			r.stepEnds()
			// The frame's owed mark has the transcript read again rereadDelay apart.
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

// A Claude Code whose version is unknown (its --version printed none) and that reports no lifecycle
// state of any input runs a turn of its own and never echoes or names the frame of the open step.
// At the frame's hand-over bound the frame is undecided and its step ends with it, so the turn
// ends (endUndecidedStep). A listed version, which writes lifecycle rows, keeps the step open past
// the frame's becoming undecided, waiting for the frame's own result or final row, only until the
// frame's pass bound, unreadBound from its hand-over, which is that same bound here: the pass ends
// the step then (passUndecided), so neither turn stays open past the frame's bound.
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

// Claude Code 2.1.310 and 2.1.311 skip a user line whose UUID they already read in the process and
// answer it with its echo alone: no command_lifecycle row, no turn and no transcript row. Each echo
// of a line they ran came after its started row. So where Claude Code writes lifecycle rows, an
// echo with no started row since the frame's hand-over takes nothing: the frame stays untaken and
// is undecided at its hand-over bound (expireFrame). That holds from the start where the version
// probe names a release that writes them, and from the first lifecycle row Claude Code reports
// where the probe named none. An echo after its started row takes the frame, an undecided one
// among them, and an echo alone still takes it from a release that writes no lifecycle rows and
// reports none. Where an echo takes the frame, it is the only evidence of the frame the bridge acts
// on when it comes, so it has taken the frame by the time the bridge reads the line after it: after
// its started row, the frame's row is lost (echo:lost) and its result held back, and the line is an
// agent's, which waits for no sync of a row; below the first release that writes lifecycle rows,
// nothing has the transcript read for the row while the step is open (seekRow). A bridge that takes
// every echo answers the first row's frame taken, and one that follows the version probe alone
// answers the second row's so; one whose echo takes nothing takes none of the last three rows'
// frames, and one whose echo passes over undecided frames does not take the frozen one.
func TestAnEchoTakesAFrameOnlyAfterItsStartedRowWhereClaudeCodeWritesLifecycleRows(t *testing.T) {
	for _, row := range []struct {
		name, script        string
		version             string
		preLifecycle, taken bool
		// held is the gate that holds back the frame's result until the echo's take is read. Such a
		// frame's row is lost (echo:lost), so its line is an agent's, with no receipts, which waits
		// for no sync of a row. frozen is the gate that holds the frame, of which Claude Code reports
		// nothing, until the bridge holds it undecided at its hand-over bound.
		held, frozen string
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

// A Send's line that comes back to the queue after Claude Code ran its frame is never written to
// that Claude Code again: Claude Code skips a line under the uuid of a write it ran and answers it
// with its echo alone (a frame that ran to its result and was written again got the echo and
// nothing else). Nothing shows the first line left Claude Code's queue unrun, so the delivery is
// held undecided, and an echo of its uuid with no started row since records no take: the first
// write's echo after its started row stays the frame's one take. A bridge that writes the line
// again writes a line Claude Code skips; one that takes every echo records a second take.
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

// identityWriter is a bridge with no loop that writes Claude Code's frames to its outputs' pending
// lines, with the bridge's clock stopped, and its journal.
func identityWriter(t *testing.T) (*bridge, *Journal) {
	t.Helper()
	b := &bridge{cfg: nativeFixture(t, ""), log: log.New(io.Discard, "", 0), offered: map[string]struct{}{},
		claimed: map[string]struct{}{}, claudeVersion: fakeClaudeVersion}
	b.cfg.Clock = &stopClock{}
	b.toClaude, b.toShim = &output{writing: true}, &output{writing: true}
	b.frames = shimwire.NewWriter(&b.encoded)
	return b, withTestJournal(t, b)
}

// linesUnder is how many lines b has written Claude Code under uuid.
func linesUnder(b *bridge, uuid string) int {
	n := 0
	for _, line := range b.toClaude.pending {
		if bytes.Contains(line.data, []byte(`"uuid":"`+uuid+`"`)) {
			n++
		}
	}
	return n
}

// A stop that ends a step without the echo of a person's Send it does not withdraw, where nothing
// shows the line the bridge wrote left Claude Code's queue unrun, leaves that Send undecided and
// owned, answered undecided, and the queue behind it waits, within the Send's pass bound: nothing
// shows the line left Claude Code's queue, so it may still run in that process, and nothing new is
// written for it while it stays undecided and owned, with its truthful hold. The queue goes past
// it at that bound, as TestASendBehindAnInputUndecidedForItsPassBoundGoesPastIt shows. A
// redelivery of the Send that comes all the same is held undecided and answered so too: no row id
// of the bridge's own is announced, and a Send N behind it is not written. A bridge that answers the
// Send not taken has Envoy deliver it again; one that writes the redelivery again writes a line
// Claude Code skips; one that hands it over under a new row id announces one, and may have the
// Send run twice.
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

// A line of claude-envoy 7.3.0 to 10.0.6 of a person's Send whose line the bridge refused while its
// frame was undecided is the bridge's own to deliver (owned), and where evidence decides Claude
// Code did not take it the bridge queues it to hand over once more (offerAgain). Claude Code skips
// the uuid of a line it read, nothing shows that line left its queue unrun, and that client knows
// no row id of the bridge's own: the Send is held undecided, nothing more of it is written, and a
// Send G behind it is not written either while the Send's pass bound runs (passUndecided; its end
// is TestAnOlderSendBehindAnInputUndecidedForItsPassBoundGoesPastIt's). A bridge that hands it over
// once more writes a line Claude Code skips; one that holds it as a line that left the queue makes
// no frame for its evidence to decide.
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

// A claude-envoy 7.3.0 card of a person's Send that comes again while the line the bridge wrote of
// it may still run, since nothing showed that line leave Claude Code's queue, is held undecided as
// that client's own line of a Send is: refused plainly at once, since that client writes none of
// its later deliveries while one waits, kept by the bridge (owned), and reported held under the
// message its envelope names (legacyCardMessage), so the person's card reads held, not delivered.
// A copy the relay brings while it is held is refused plainly too. A bridge that reads no message
// off the card reports no hold of it and leaves its request, and that client, waiting.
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

// A stop pressed while a frame Claude Code reports nothing of is undecided takes out the Send G
// saved behind that frame: G's withdrawal joins the batch the stop makes durable before its cancel
// and interrupt. The frame is one a Claude Code of unknown version ended its step on without
// echoing or writing it, which the read after that step left undecided before its bound, and the
// stop is of the turn Claude Code then runs of its own (quietScript). The quiet Claude Code answers
// neither, so no result comes by the stop's bound, and the stop did not take: it is answered
// not_taken, naming nothing, gives G back, and G's receipts line is never refused. The frame stays
// owned and undecided, and is taken by its echo, or its row where a read finds that first, once
// Claude Code goes on, its take sending its settled line; G, its line saved, is handed over after
// it, once. A bridge that keeps the withdrawal answers the stop stopped naming G, refuses G's
// receipts line, and never hands G over.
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
	// The stop cancels the frame, which Claude Code reports nothing of, before its interrupt; the
	// quiet Claude Code reads that cancel once thawed, and answers it false.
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

// agentUUID is the attempt of an agent's message no other UUID of a test is a family of.
const agentUUID = "66666666-6666-4666-8666-666666666666"

// answeredUndecidedWithin reads c's next answer, which must hold delivery id undecided, and fails
// where none comes within a few seconds: the current claude-envoy writes none of its later lines
// while this one waits for its answer.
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

// frozenChain is a rig whose Claude Code, of unknown version and reporting no lifecycle state,
// reads a frame, ends its step without echoing or writing it, and then runs a turn of its own and
// reports nothing more until the test releases "thaw" (quietScript), and the current
// claude-envoy's one connection, on which it wrote that frame's line and then, each once the one
// before it was answered, the Send G it accepted a second after the hand-over, an agent's message
// A, and the Send H it accepted four seconds after it. Each of the three waits behind the frame.
type frozenChain struct {
	r                  *rig
	chain              *inboxClient
	turn               string
	g, h               map[string]any
	a                  InboxDelivery
	gAttempt, hAttempt HeldAttempt
}

// heldBehindFrozen runs a frozenChain on clock reporting to held, with its journal's file under
// the test where files is set: the read after the frame's step leaves it undecided, before its
// bound, and its line answered undecided, and G, A and H, each once the journal holds its exact
// frame and its undecided mark durable, are answered undecided too, with no refusal and no take,
// which lets the client write its next line. Each Send is reported held behind_undecided on its own
// attempt within unreadBound of its acceptance, and the session's count of four held
// behind_undecided follows. turn is Claude Code's own turn, which runs while they wait.
func heldBehindFrozen(t *testing.T, held *fakeHeld, clock *advanceClock, files *journalFiles) *frozenChain {
	t.Helper()
	c := chainBehindFrozen(t, held, clock, files)
	c.r.reported(held, heldCall{method: "Session", count: 4, reason: HeldBehindUndecided})
	return c
}

// chainBehindFrozen is heldBehindFrozen up to the session's count, which a row about a stop does
// not wait for, so a bridge that reports no such count still reaches the stop.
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

// settledOnce reads from receipts one settled line of each of attempts, in that order, and then no
// other line.
func settledOnce(receipts *inboxClient, attempts ...JournalAttempt) {
	receipts.t.Helper()
	for _, a := range attempts {
		receipts.receipt(JournalAckSettled, a.ID, a.UUID, 0)
	}
	receipts.noAnswer()
}

// The current claude-envoy, which marks its lines take_receipts, writes the next line of its one
// connection only once the one before it is answered. A line it wrote behind a frame Claude Code
// reports nothing of is answered undecided once its exact frame and undecided mark are durable
// (heldBehindFrozen), so each Send behind it reaches the bridge and is shown waiting within
// unreadBound. Once Claude Code goes on, the frame's echo, or its row where a read finds that
// first, takes it, the bridge hands G, A and H over once each, in order, from the frames it saved,
// and each take sends one settled line.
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

// A stop of the frame's turn withdraws the person's Sends G and H, held behind it and answered
// undecided, as it withdraws any person's Send it captured queued: its answer names both, and
// neither reaches Claude Code. The journal holds their saved frames, so their withdrawn records
// join the batch the stop makes durable before its cancel and interrupt. The
// withdrawals stay provisional until the stop's result, which may yet give them back, so the
// receipts connection gets no refused line while the frozen Claude Code holds the turn; once the
// turn's result comes, it gets one refused line of each, its first refusal, with the withdrawal's
// reason, since their client holds each until a settled or refused line: claude-envoy ends a hold
// on such a line (legion-inbox.ts, receiptLine), and its next offer of the Send is answered
// withdrawn. The agent's message A is no Send a stop withdraws, and is handed over once the turn
// ends. Acknowledged, no line is sent again, by this bridge or the next.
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
	// The stop cancels the frame, which Claude Code reports nothing of, before its interrupt; the
	// frozen Claude Code reads that cancel first, answers it false once thawed, and runs the frame.
	c.r.waitFor("Claude Code to read the stop's cancel", func() bool { return strings.Contains(c.r.recorded(), "cancel_async_message") })
	receipts.noAnswer()
	c.r.release("thaw")
	// The frame's take and the stop's result, which makes its withdrawals, race: their lines come
	// in either order.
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

// A restart of the bridge while G, A and H are held behind the frame: the journal holds each one's
// exact frame and undecided mark, so the next bridge hands each over once, in order, though no
// client writes its line again, and each take sends one settled line. The frame stays owned and
// undecided, never handed over: the capture of a Claude Code of unknown version is not known to see
// every model call, so nothing could bar its replay (coverage.go).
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

// silentScript is a frame the fake Claude Code reads and then reports nothing of, ever: no state,
// no echo, no row and no result, as a Claude Code that lost the frame does. The fake writes the
// bridge one line that is no JSON instead, which the bridge logs (notJSONLogged("F-silent")).
const silentScript = "script line:F-silent"

// passingChain is a session whose person's Send F Claude Code reported nothing of for unreadBound
// after its hand-over, so F is undecided, and whose person's Send G, which its client wrote a
// second after that hand-over, waits behind F: G is reported held behind_undecided, its frame is
// saved, and its line is answered undecided. undecidedAt is the clock's time when F became
// undecided.
type passingChain struct {
	f, g        *inboxClient
	gUUID       string
	gAttempt    HeldAttempt
	undecidedAt time.Duration
}

// undecidedBehindSilent runs a passingChain on r, whose Claude Code has shown lifecycle states,
// with fScript and gScript the contents of F and G.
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

// notPastYet holds that the bridge wrote G nowhere while F is still within its pass bound.
func notPastYet(t *testing.T, r *rig, gUUID string) {
	t.Helper()
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(gUUID) != 0 }) {
		t.Fatalf("the bridge wrote G within F's pass bound:\n%s", claudeRead(r.recorded()))
	}
}

// loggedWithin waits five seconds at most for r's bridge to log text.
func loggedWithin(t *testing.T, r *rig, text string) {
	t.Helper()
	within(t, r, "the log line "+strconv.Quote(text), func() bool { return strings.Contains(r.log.String(), text) })
}

// untoldLine reads receipts' next line, which must be the transcript_unread line of the Send id,
// uuid, with a reason: whether Claude Code took it cannot be told.
func untoldLine(t *testing.T, r *rig, receipts *inboxClient, id, uuid string) {
	t.Helper()
	if line := receipts.lineFor("the transcript_unread line of " + id); line.Kind != JournalAckUnsynced || line.ID != id || line.UUID != uuid || line.Error == "" {
		t.Fatalf("receipts line %+v, want the transcript_unread line of %s/%s with a reason; the bridge logged:\n%s", line, id, uuid, r.log)
	}
}

// A person's Send F that Claude Code reports nothing of is undecided unreadBound after its
// hand-over, and the person's Send G behind it waits, reported behind_undecided. G waits so only
// until F's pass bound, unreadBound from F's hand-over, which is that same time, since a frame
// Claude Code may never decide would otherwise hold the session until its next start: then F's open
// step ends, G goes to Claude Code once, from its saved frame, and runs; its hold is reported
// awaiting_take, which ends its behind_undecided line, and its take clears it and sends its settled
// line. F stays owned and undecided and its hold as the undecided input is never cleared; the
// receipts connection gets its transcript_unread line, with which claude-envoy posts the
// cannot-tell reply, and no settled or refused line of it; and a later line of F is answered
// undecided and never written. A bridge that holds G until the next start never writes it.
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

// After F, undecided, let G go past it at its pass bound and G's turn reached a model through the
// capture, the bridge is killed and the session restarts. The journal holds F's unsynced record,
// which owes its client the transcript_unread line, and no take of F: the restart leaves F
// undecided, barred from a replay by G's model response after F's hand-over, and never hands it
// over, also when its client offers F's line again, which is answered undecided; F's
// transcript_unread line, which its client had not acknowledged, comes again on the new receipts
// connection, with no settled or refused line of F, and F's hold as the undecided input is
// reported again, never cleared. A bridge whose G waits behind F until the next start never runs G,
// so no model response bars F's replay.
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

// claude-envoy 7.3.0's Send F, which a Claude Code of unknown version reporting no lifecycle state
// ends its step on without echoing or writing it, is undecided once the read after that step finds
// no row of it, before its bound, and its line refused plainly; Claude Code then runs a turn of its
// own until "thaw". The 7.3.0 Send G that client then writes is saved behind F, refused plainly, and
// reported held behind_undecided under its message. G waits so until F's pass bound, unreadBound
// from F's hand-over, and no longer: then G goes to Claude Code once, from its saved frame,
// reported awaiting_take, and runs once Claude Code goes on, its take clearing its
// hold. F keeps its undecided_input hold, the line that tells its person whether it arrived cannot
// be told, since that client posts no cannot-tell reply. Neither F's line, which that client offers
// again, nor Claude Code's later prompt_check drop of F hands F over again: its person may have
// sent it again. That drop gives F up at once instead: its count is journaled as the third, and the
// bridge posts the drop's give-up reply once, which settles the attempt and ends its hold at
// Dispatch. A bridge that holds G until the next start never writes it; one that offers F again at
// its drop runs F after G; one that only counts the drop leaves F held with no word.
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

// An agent's message whose reads failed until its bound, and that a read then finds no row of, is
// held undecided as a frame offered again with no sign that it left Claude Code's queue: the
// person's Send N its client writes then waits behind it, answered undecided and reported
// behind_undecided. N waits so for unreadBound from the message's becoming undecided, and no
// longer: then N goes to Claude Code once and is taken by the read after its step, which sends its
// settled line. The agent's message stays owed: never written again, its line, offered again, left
// pending. The message's bounds run as in
// TestReadsThatKeepFailingRefuseAnAgentsMessageAndKeepItUntilItsRowDecidesIt, but the clock is
// raised no further than they need, so the pass bound its being held undecided starts ends only
// once the test raises the clock past it. While N waits, the bridge's clock starts one read for
// the held message, which finds no row, and the clock's next read falls past the pass bound
// (rereadOwed). A bridge that holds N until the next start never writes it.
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
	// The test ends the clock's read only once the clock's fifth wait, which ends past the pass
	// bound, is set: a read the clock started after that end would still be under way when N's
	// step ends, and so would not cover N.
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

// time is how far c has run: the newest deadline of a timer it fired.
func (c *stopClock) time() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Evidence that decides F within its pass bound decides it as it would with no bound: its echo
// takes it, or a prompt_check result naming it refuses it, each with its receipts line, and G goes
// to Claude Code and runs once F is decided. F is a frame a Claude Code of unknown version ended its
// step on without echoing or writing it, which the read after that step left undecided before its
// bound, so the person's Send G its client then writes waits behind F, reported behind_undecided
// and answered undecided; Claude Code then runs a turn of its own until "thaw" (quietScript). The
// bound that then passes does nothing: no transcript_unread line of F follows. A bridge whose bound
// outlives F's decision tells F's client that whether F arrived cannot be told after it was decided.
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

// A stop pressed while F is undecided, within its pass bound, takes out the Send G saved behind F,
// and gives it back where it does not take, as Claude Code, which reports nothing of F, gives no
// result by the stop's bound: G waits behind F again, and goes past F at F's pass bound, once, and
// runs. F is a frame a Claude Code of unknown version ended its step on without echoing or writing
// it, which the read after that step left undecided before its bound, and the stop is of the turn
// Claude Code then runs of its own (quietLostScript). A bridge that holds G until the next start
// leaves the session's queue held after the stop.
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
