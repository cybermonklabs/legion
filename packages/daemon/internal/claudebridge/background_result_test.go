package claudebridge

// A result of another turn that ends a Send's step before Claude Code takes the Send must not
// answer the Send not taken: the order below is Claude Code 2.1.310's own, recorded.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// e6ScriptEnv names, in the copy of the test binary that plays Claude Code, the order it takes
// the Send in (e6Scripts).
const e6ScriptEnv = "E6_SCRATCH_SCRIPT"

// e6Recorded is matrix/soak-legion-e6hold-2.1.310/soak-hold-2.1.310/native.stdout.3.jsonl of
// gs://theorem-build-io/out/legion/linux-2471/e6-20261213-crbf/e6-matrix.tar.gz, by line number:
// Claude Code 2.1.310's own lines around attempt ec5de65a, each cut to the members a bridge reads
// and the ids that name the line.
var e6Recorded = map[int]string{
	32: `{"type":"command_lifecycle","command_uuid":"412bb57f-fa7a-482e-b127-2033b71e446d","state":"queued","uuid":"f7d1f0ed-d33e-440a-a88e-67407f7b424f","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	33: `{"type":"command_lifecycle","command_uuid":"412bb57f-fa7a-482e-b127-2033b71e446d","state":"started","uuid":"c2647065-b7a0-44ea-ac92-5d21eea53bc7","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	34: `{"type":"system","subtype":"init","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","model":"claude-sonnet-4-5","claude_code_version":"2.1.310","uuid":"9e3825c0-ec64-4b59-b9bc-2ef914bad8b7","user_message_uuids":["412bb57f-fa7a-482e-b127-2033b71e446d"]}`,
	35: `{"type":"system","subtype":"task_updated","task_id":"bi1qxy2y5","run_id":"0mxmf0vbf-cff5f122","patch":{"status":"completed","end_time":1797200923933},"uuid":"eb713b55-65e1-4729-9532-87195ee6e75f","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	36: `{"type":"system","subtype":"task_notification","task_id":"bi1qxy2y5","run_id":"0mxmf0vbf-cff5f122","tool_use_id":"toolu_511c4ab548ca4da8a6b053c3a36edac5","status":"completed","summary":"Background command \"E6 background completion witness\" completed (exit code 0)","uuid":"581f36b8-23d7-430b-95e3-d5b72ea35029","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	37: `{"type":"system","subtype":"background_tasks_changed","tasks":[],"uuid":"cd4d817a-fbb8-445c-82a9-acb540cbe7fe","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	38: `{"type":"user","message":{"role":"user","content":[{"text":"E6_SLOW_SOAK_10","type":"text"}]},"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","parent_tool_use_id":null,"uuid":"412bb57f-fa7a-482e-b127-2033b71e446d","timestamp":"2026-12-13T22:28:43.036Z","isReplay":true}`,
	39: `{"type":"assistant","message":{"id":"msg_fe39c796078d42d9b46baaa537469b66","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"E6_ACK"}]},"parent_tool_use_id":null,"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","uuid":"57291f94-ccdc-4587-83d6-adc74a75cc95","timestamp":"2026-12-13T22:28:45.346Z","user_message_uuid":"412bb57f-fa7a-482e-b127-2033b71e446d","user_message_uuids":["412bb57f-fa7a-482e-b127-2033b71e446d"]}`,
	40: `{"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","terminal_reason":"completed","is_error":false,"num_turns":1,"subtype":"success","api_error_status":null,"result":"E6_ACK","type":"result","uuid":"5b584058-889a-4db6-9f1f-7fece3be5c08","user_message_uuid":"412bb57f-fa7a-482e-b127-2033b71e446d","user_message_uuids":["412bb57f-fa7a-482e-b127-2033b71e446d"],"queued_turn_count":0,"result_index":3}`,
	41: `{"type":"command_lifecycle","command_uuid":"412bb57f-fa7a-482e-b127-2033b71e446d","state":"completed","uuid":"cdb930d5-6958-4e7a-8224-d0dd10f90bce","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	42: `{"type":"command_lifecycle","command_uuid":"ec5de65a-7fa1-4f66-b398-fe46ba552c02","state":"queued","uuid":"af8b1786-fe72-4111-9694-0a917062f094","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	43: `{"type":"system","subtype":"init","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","model":"claude-sonnet-4-5","claude_code_version":"2.1.310","uuid":"a7788be9-7c2a-4c67-bd4f-ced83c2e5f25"}`,
	44: `{"type":"assistant","message":{"id":"msg_54eaa0eebc964604aea0ca5be6d22df6","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"E6_ACK"}]},"parent_tool_use_id":null,"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","uuid":"6e926bc4-c19c-41f9-907d-7c877794af15","timestamp":"2026-12-13T22:28:45.503Z"}`,
	45: `{"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","terminal_reason":"completed","origin":{"kind":"task-notification","producer":"session-task","runId":"0mxmf0vbf-cff5f122"},"is_error":false,"num_turns":1,"subtype":"success","api_error_status":null,"result":"E6_ACK","type":"result","uuid":"095d4853-2de4-45cb-abf2-5f1c4c573903","queued_turn_count":0,"result_index":4}`,
	46: `{"type":"command_lifecycle","command_uuid":"ec5de65a-7fa1-4f66-b398-fe46ba552c02","state":"started","uuid":"badc1d55-ab8c-4b91-9e7f-42ca5ee20ab3","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	47: `{"type":"command_lifecycle","command_uuid":"37b86819-a67d-4f58-b251-08ef1436a604","state":"queued","uuid":"70bac8d8-c58f-4db7-8a0d-9e7f959b2687","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	48: `{"type":"system","subtype":"init","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","model":"claude-sonnet-4-5","claude_code_version":"2.1.310","uuid":"d9301111-8b21-4d8e-b5c3-392f0b3fd83b","user_message_uuids":["ec5de65a-7fa1-4f66-b398-fe46ba552c02"]}`,
	49: `{"type":"user","message":{"role":"user","content":[{"text":"E6_SLOW_SOAK_11","type":"text"}]},"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","parent_tool_use_id":null,"uuid":"ec5de65a-7fa1-4f66-b398-fe46ba552c02","timestamp":"2026-12-13T22:28:45.521Z","isReplay":true}`,
	50: `{"type":"assistant","message":{"id":"msg_ccda20d831cd44f0a92bd6b529f9bca6","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"E6_ACK"}]},"parent_tool_use_id":null,"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","uuid":"bde8a9da-82a4-414f-b287-7f36b2477c96","timestamp":"2026-12-13T22:28:47.861Z","user_message_uuid":"ec5de65a-7fa1-4f66-b398-fe46ba552c02","user_message_uuids":["ec5de65a-7fa1-4f66-b398-fe46ba552c02"]}`,
	51: `{"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","terminal_reason":"completed","is_error":false,"num_turns":1,"subtype":"success","api_error_status":null,"result":"E6_ACK","type":"result","uuid":"45d7a191-df51-43c3-acf8-09113de4a600","user_message_uuid":"ec5de65a-7fa1-4f66-b398-fe46ba552c02","user_message_uuids":["ec5de65a-7fa1-4f66-b398-fe46ba552c02"],"queued_turn_count":0,"result_index":5}`,
	52: `{"type":"command_lifecycle","command_uuid":"ec5de65a-7fa1-4f66-b398-fe46ba552c02","state":"completed","uuid":"93a4e420-32ee-4eec-b86f-cdf4b7f4ad3b","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	53: `{"type":"command_lifecycle","command_uuid":"37b86819-a67d-4f58-b251-08ef1436a604","state":"started","uuid":"cc2e96bf-9864-4697-a804-927c7656e766","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
	54: `{"type":"system","subtype":"init","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","model":"claude-sonnet-4-5","claude_code_version":"2.1.310","uuid":"7cd3c9c7-ae25-4b0a-8c38-6a3bd76fbc7f","user_message_uuids":["37b86819-a67d-4f58-b251-08ef1436a604"]}`,
	55: `{"type":"user","message":{"role":"user","content":[{"text":"E6_SLOW_SOAK_12","type":"text"}]},"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","parent_tool_use_id":null,"uuid":"37b86819-a67d-4f58-b251-08ef1436a604","timestamp":"2026-12-13T22:28:47.880Z","isReplay":true}`,
	56: `{"type":"assistant","message":{"id":"msg_91463facb32e4aa5a7e138486b82d8cd","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"E6_ACK"}]},"parent_tool_use_id":null,"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","uuid":"d8ee6e98-f9eb-47fa-a2f7-e731483e4823","timestamp":"2026-12-13T22:28:50.181Z","user_message_uuid":"37b86819-a67d-4f58-b251-08ef1436a604","user_message_uuids":["37b86819-a67d-4f58-b251-08ef1436a604"]}`,
	57: `{"session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd","terminal_reason":"completed","is_error":false,"num_turns":1,"subtype":"success","api_error_status":null,"result":"E6_ACK","type":"result","uuid":"44f4c3f6-6859-4e45-9f39-1ac60f493d16","user_message_uuid":"37b86819-a67d-4f58-b251-08ef1436a604","user_message_uuids":["37b86819-a67d-4f58-b251-08ef1436a604"],"queued_turn_count":0,"result_index":6}`,
	58: `{"type":"command_lifecycle","command_uuid":"37b86819-a67d-4f58-b251-08ef1436a604","state":"completed","uuid":"c30d1bf2-78e9-474d-a7a6-28fb1200d976","session_id":"e6d43eab-5d74-4065-b9cb-c341a1e01abd"}`,
}

// e6Deliveries are the recorded case's three inbox lines (events.jsonl:24,26,28), by content.
// main's InboxDelivery has no uuid member, so its decode drops the uuid and its bridge writes the
// Send to Claude Code without one; 68450d21's writes it with the uuid.
var e6Deliveries = map[string]map[string]string{
	"E6_SLOW_SOAK_10": {"id": "delivery-5e5e1083-dd9d-4ca4-a70e-ad48b60e5fd7", "uuid": "412bb57f-fa7a-482e-b127-2033b71e446d",
		"message": "61f1e410-267a-4545-96f5-c3eebc5a28f1", "content": "E6_SLOW_SOAK_10"},
	"E6_SLOW_SOAK_11": {"id": "delivery-461c9df4-dd69-40e6-b2ee-83420d80e9e9", "uuid": "ec5de65a-7fa1-4f66-b398-fe46ba552c02",
		"message": "d867afb4-93eb-4076-8013-a15f5b828924", "content": "E6_SLOW_SOAK_11"},
	"E6_SLOW_SOAK_12": {"id": "delivery-44bfed28-76dc-4971-b4d1-6433ad6cd67e", "uuid": "37b86819-a67d-4f58-b251-08ef1436a604",
		"message": "55618013-ef09-45fa-9d3e-c85b1ff54330", "content": "E6_SLOW_SOAK_12"},
}

// e6Scripts is what Claude Code writes for each user message it reads, by the message's text: a
// number is a recorded line (e6Recorded), a string a gate the test opens (rig.release).
// "background-first" is the recorded order: Claude Code queues the Send (42), runs the turn its
// finished background task owes (43-45), whose result names no user message, and only then takes
// the Send (46, 48-52). "taken-first" is the control: the same lines, with the Send taken before
// that turn.
func e6Scripts(script string) map[string][]any {
	send := map[string][]any{
		"background-first": {42, 43, 44, "first", 45, "second", 46, 48, 49, 50, 51, 52},
		"taken-first":      {42, 46, 48, "first", 49, 50, 51, 52, "second", 43, 44, 45},
	}[script]
	return map[string][]any{
		"E6_SLOW_SOAK_10": {32, 33, 34, 35, 36, 37, 38, 39, "soak-10-result", 40, 41},
		"E6_SLOW_SOAK_11": send,
		"E6_SLOW_SOAK_12": {47, 53, 54, 55, 56, 57, 58},
	}
}

// TestE6ScratchClaudeCode is the Claude Code of the copies of the test binary that
// TestE6AResultOfAnotherTurnBeforeTheTake starts; run any other way it skips.
func TestE6ScratchClaudeCode(t *testing.T) {
	script := os.Getenv(e6ScriptEnv)
	if script == "" {
		t.Skip("plays Claude Code only in a copy TestE6AResultOfAnotherTurnBeforeTheTake starts")
	}
	os.Exit(e6ClaudeCode(script))
}

// e6ClaudeCode plays Claude Code as e6Scripts says, recording what it reads and writes beside the
// rig's record ("in", "out line", "out gate", "out done").
func e6ClaudeCode(script string) int {
	// Under Bazel the test binary's main catches SIGTERM; Claude Code ends on it.
	signal.Reset(syscall.SIGTERM)
	recordPath := os.Getenv("FAKE_CLAUDE_RECORD")
	record, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer record.Close()
	fmt.Fprintf(record, "argv %s\n", strings.Join(os.Args[1:], " "))
	fmt.Fprintf(record, "inbox %s\n", os.Getenv(InboxVariable))
	gate := func(name string) {
		fmt.Fprintf(record, "out gate %s\n", name)
		path := filepath.Join(filepath.Dir(recordPath), name)
		for os.Remove(path) != nil {
			time.Sleep(5 * time.Millisecond)
		}
	}
	write := func(line []byte) { fmt.Fprintf(os.Stdout, "%s\n", line) }
	scripts := e6Scripts(script)
	// The recording names the uuids its own bridge wrote; this bridge writes a fresh one per input,
	// so each recorded uuid is read as the one written for the same Send.
	identities := make(map[string]string)
	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil {
			return 3
		}
		fmt.Fprintf(record, "in %s", line)
		var in struct {
			Type      string          `json:"type"`
			RequestID string          `json:"request_id"`
			UUID      string          `json:"uuid"`
			Message   json.RawMessage `json:"message"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if json.Unmarshal(line, &in) != nil {
			return 3
		}
		if in.Type == "control_request" && in.Request.Subtype == "initialize" {
			fakeClaudeReply(write, stopFixture("resume-initialize.jsonl")[0], in.RequestID)
			continue
		}
		var user struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if in.Type != "user" || json.Unmarshal(in.Message, &user) != nil || len(user.Content) == 0 {
			return 3
		}
		text := user.Content[0].Text
		steps, ok := scripts[text]
		if !ok {
			return 3
		}
		if in.UUID != "" {
			identities[e6Deliveries[text]["uuid"]] = in.UUID
		}
		for _, step := range steps {
			n, isLine := step.(int)
			if !isLine {
				gate(step.(string))
				continue
			}
			recorded := e6Recorded[n]
			for recordedUUID, nativeUUID := range identities {
				recorded = strings.ReplaceAll(recorded, recordedUUID, nativeUUID)
			}
			switch {
			case strings.HasPrefix(recorded, `{"type":"command_lifecycle"`) && in.UUID == "":
				// Claude Code 2.1.310 writes these rows only for an input that carries its own
				// uuid: the case's seed, which carries none, has none (native.stdout.1.jsonl:1-6),
				// and E6_BASELINE, which carries one, has three (:7-13).
				continue
			case strings.Contains(recorded, `"isReplay":true`) && in.UUID != "":
				// Claude Code appends the user row of each input it takes; 68450d21 reads it.
				if err := e6AppendRow(in.UUID, in.Message); err != nil {
					fmt.Fprintln(record, "transcript", err)
					return 3
				}
			}
			write([]byte(recorded))
			fmt.Fprintf(record, "out line %d\n", n)
		}
		fmt.Fprintf(record, "out done %s\n", text)
	}
}

// e6AppendRow appends the user row of uuid to the session's transcript under CLAUDE_CONFIG_DIR, as
// one write of one whole line.
func e6AppendRow(uuid string, message json.RawMessage) error {
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	row, err := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "sessionId": sessionID, "message": message})
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(row, '\n'))
	return errors.Join(err, file.Close())
}

// e6Answer is one inbox answer and when the test read it.
type e6Answer struct {
	InboxAnswer
	at time.Time
}

// TestE6AResultOfAnotherTurnBeforeTheTake drives the bridge through the order E6 recorded on real
// Claude Code 2.1.310 (REPORT.md, soak-hold-2.1.310, attempt ec5de65a): E6_SLOW_SOAK_11 is
// written as the next step of E6_SLOW_SOAK_10's turn while a background task's completion turn is
// due; Claude Code queues it, runs that turn, whose result names no user message, and takes the
// Send after that result. A Send must be answered once, taken, and only once Claude Code has
// written its echo. The second row adds E6_SLOW_SOAK_12, which arrives while the Send waits, as it
// did in the recording. The control has Claude Code take the Send before the completion turn.
// Each row logs what each side wrote, the frames, the answers and when they came.
func TestE6AResultOfAnotherTurnBeforeTheTake(t *testing.T) {
	for _, row := range []struct {
		name, script string
		next         bool
	}{
		{name: "the completion turn first, as recorded", script: "background-first"},
		{name: "the completion turn first, the next Send queued, as recorded", script: "background-first", next: true},
		{name: "control: the Send taken first", script: "taken-first"},
	} {
		t.Run(row.name, func(t *testing.T) { e6Run(t, row.script, row.next) })
	}
}

func e6Run(t *testing.T, script string, next bool) {
	// The rig's Claude Code is a copy of this test binary. fakeClaudeEnv=0, the later value in the
	// copy's environment, has TestMain run the tests there rather than fakeClaude, and -test.run
	// picks the one that plays e6Scripts. The testing package parses nothing after "--"; the
	// bridge finds the session there.
	r := newRigWithEnv(t, []string{fakeClaudeEnv + "=0", e6ScriptEnv + "=" + script},
		"-test.run=^TestE6ScratchClaudeCode$", "--", "-p", "--resume", sessionID)
	start := time.Now()
	var timeline []string
	note := func(format string, args ...any) {
		timeline = append(timeline, fmt.Sprintf("%7.3fs  %s", time.Since(start).Seconds(), fmt.Sprintf(format, args...)))
	}
	defer func() { t.Logf("%s:\n%s\nthe bridge logged:\n%s", t.Name(), strings.Join(timeline, "\n"), r.log) }()

	inbox := r.dialInbox()
	answers := make(chan e6Answer, 8)
	go func(out chan<- e6Answer) {
		defer close(out)
		for {
			line, err := inbox.answers.ReadBytes('\n')
			if err != nil {
				return
			}
			var answer InboxAnswer
			_ = json.Unmarshal(line, &answer)
			out <- e6Answer{answer, time.Now()}
		}
	}(answers)
	var got []e6Answer
	seen := 0
	// settle notes what Claude Code read and wrote since the last call, then gives the bridge 300 ms
	// to act on it, noting each frame it wrote to the shim and each inbox answer.
	settle := func(what string) {
		note("%s", what)
		recorded := r.recorded()
		lines := strings.Split(recorded, "\n")
		lines = lines[:len(lines)-1] // the last element is what follows the last newline
		for _, line := range lines[seen:] {
			if described := e6DescribeRecord(line); described != "" {
				note("    %s", described)
			}
		}
		seen = len(lines)
		window := time.After(300 * time.Millisecond)
		for {
			select {
			case frame := <-r.frames:
				line, _ := json.Marshal(frame)
				note("    bridge -> shim: %s", line)
			case answer, ok := <-answers:
				if !ok {
					answers = nil
					continue
				}
				got = append(got, answer)
				line, _ := json.Marshal(answer.InboxAnswer)
				note("    inbox answer: %s", line)
			case <-window:
				return
			}
		}
	}
	reached := func(mark string) {
		r.t.Helper()
		r.waitFor("Claude Code to record "+mark, func() bool { return strings.Contains(r.recorded(), "\nout "+mark+"\n") })
	}
	queued := func(content string) {
		inbox.writeLine(e6Deliveries[content])
		r.logged("Envoy delivery " + e6Deliveries[content]["id"] + " waits for the next step")
	}

	inbox.writeLine(e6Deliveries["E6_SLOW_SOAK_10"])
	reached("gate soak-10-result")
	settle("Claude Code holds E6_SLOW_SOAK_10's result (gate soak-10-result)")
	queued("E6_SLOW_SOAK_11")
	settle("the bridge queued E6_SLOW_SOAK_11 behind E6_SLOW_SOAK_10's step")
	r.release("soak-10-result")
	reached("gate first")
	settle("Claude Code holds at gate first")
	if next {
		queued("E6_SLOW_SOAK_12")
		settle("the bridge queued E6_SLOW_SOAK_12")
	}
	first := time.Now()
	r.release("first")
	reached("gate second")
	settle("gate first opened; Claude Code holds at gate second")
	second := time.Now()
	r.release("second")
	last := "E6_SLOW_SOAK_11"
	if next {
		last = "E6_SLOW_SOAK_12"
	}
	reached("done " + last)
	settle("gate second opened; Claude Code wrote the rest")

	when := func(at time.Time) string {
		switch {
		case at.Before(first):
			return "before gate first opened"
		case at.Before(second):
			return fmt.Sprintf("%v after gate first opened, while Claude Code still held gate second", at.Sub(first).Round(time.Millisecond))
		default:
			return fmt.Sprintf("%v after gate second opened", at.Sub(second).Round(time.Millisecond))
		}
	}
	// echoed is when the gate that lets out the Send's echo opened.
	echoed := second
	if script == "taken-first" {
		echoed = first
	}
	check := func(content string, echoed time.Time) {
		id := e6Deliveries[content]["id"]
		var mine []e6Answer
		for _, answer := range got {
			if answer.ID == id {
				mine = append(mine, answer)
				note("%s answered ok=%t %q, %s", content, answer.OK, answer.Error, when(answer.at))
			}
		}
		switch {
		case len(mine) != 1:
			t.Errorf("%s was answered %d times, want once", content, len(mine))
		case !mine[0].OK:
			t.Errorf("%s was answered %q %s, want it taken once Claude Code wrote its echo", content, mine[0].Error, when(mine[0].at))
		case mine[0].at.Before(echoed):
			t.Errorf("%s was answered taken %s, before Claude Code wrote its echo", content, when(mine[0].at))
		}
	}
	check("E6_SLOW_SOAK_11", echoed)
	if next {
		check("E6_SLOW_SOAK_12", second)
	}
}

// e6Names names the recorded user messages' uuids.
var e6Names = map[string]string{
	"412bb57f-fa7a-482e-b127-2033b71e446d": "E6_SLOW_SOAK_10",
	"ec5de65a-7fa1-4f66-b398-fe46ba552c02": "E6_SLOW_SOAK_11",
	"37b86819-a67d-4f58-b251-08ef1436a604": "E6_SLOW_SOAK_12",
}

// e6DescribeRecord is one line of the copy's record in words, "" for the lines that only set the
// rig up.
func e6DescribeRecord(line string) string {
	var head struct {
		Type        string          `json:"type"`
		Subtype     string          `json:"subtype"`
		State       string          `json:"state"`
		CommandUUID string          `json:"command_uuid"`
		UUID        string          `json:"uuid"`
		UUIDs       []string        `json:"user_message_uuids"`
		Message     json.RawMessage `json:"message"`
		Request     struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
		Origin *struct {
			Kind string `json:"kind"`
		} `json:"origin"`
	}
	names := func() string {
		if len(head.UUIDs) == 0 {
			return "names no user message"
		}
		var named []string
		for _, uuid := range head.UUIDs {
			named = append(named, e6Names[uuid])
		}
		return "names " + strings.Join(named, ",")
	}
	switch {
	case strings.HasPrefix(line, "in "):
		_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "in ")), &head)
		if head.Type == "control_request" {
			return "bridge -> Claude Code: control_request " + head.Request.Subtype
		}
		var user struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal(head.Message, &user)
		text := ""
		if len(user.Content) > 0 {
			text = user.Content[0].Text
		}
		uuid := head.UUID
		if uuid == "" {
			uuid = "none"
		}
		return fmt.Sprintf("bridge -> Claude Code: user %s (uuid %s)", text, uuid)
	case strings.HasPrefix(line, "out gate "):
		return "Claude Code holds at gate " + strings.TrimPrefix(line, "out gate ")
	case strings.HasPrefix(line, "out line "):
		var n int
		_, _ = fmt.Sscanf(line, "out line %d", &n)
		_ = json.Unmarshal([]byte(e6Recorded[n]), &head)
		var what string
		switch head.Type {
		case "command_lifecycle":
			what = fmt.Sprintf("command_lifecycle %s of %s", head.State, e6Names[head.CommandUUID])
		case "system":
			what = "system " + head.Subtype
			if head.Subtype == "init" {
				what += ", " + names()
			}
		case "user":
			what = "echo of " + e6Names[head.UUID]
		case "assistant":
			what = "assistant, " + names()
		case "result":
			what = "result, " + names()
			if head.Origin != nil {
				what += ", origin " + head.Origin.Kind
			}
		}
		return fmt.Sprintf("Claude Code -> bridge: recorded line %d, %s", n, what)
	case strings.HasPrefix(line, "out done "), strings.HasPrefix(line, "transcript "):
		return "Claude Code: " + strings.TrimPrefix(line, "out ")
	}
	return ""
}
