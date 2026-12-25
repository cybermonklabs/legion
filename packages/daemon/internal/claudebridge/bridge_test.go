package claudebridge

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const fakeClaudeEnv = "LEGION_TEST_FAKE_CLAUDE"

const fakeClaudeGateEnv = "FAKE_CLAUDE_GATE"

const fakeClaudeGateDeadlineEnv = "FAKE_CLAUDE_GATE_DEADLINE"

type stopClock struct {
	mu      sync.Mutex
	raised  bool
	now     time.Duration
	ceiling time.Duration
	waiting []stopTimer
}

type stopTimer struct {
	length, deadline time.Duration
	fires            chan time.Time
}

func (c *stopClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Unix(0, 0).Add(c.now)
}

func (c *stopClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := stopTimer{length: d, deadline: c.now + d, fires: make(chan time.Time, 1)}
	if !c.fire(timer) {
		c.waiting = append(c.waiting, timer)
	}
	return timer.fires
}

func (c *stopClock) raise(ceiling time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.raised, c.ceiling = true, ceiling
	waiting := c.waiting
	slices.SortStableFunc(waiting, func(x, y stopTimer) int { return cmp.Compare(x.deadline, y.deadline) })
	c.waiting = nil
	for _, timer := range waiting {
		if !c.fire(timer) {
			c.waiting = append(c.waiting, timer)
		}
	}
}

func (c *stopClock) fire(timer stopTimer) bool {
	if !c.raised || timer.deadline > c.ceiling {
		return false
	}
	c.now = max(c.now, timer.deadline)
	timer.fires <- time.Unix(0, 0).Add(c.now)
	return true
}

func TestMain(m *testing.M) {
	if os.Getenv(fakeClaudeEnv) == "1" {
		os.Exit(fakeClaude())
	}
	if i := slices.Index(os.Args, "--settings"); os.Getenv(fakeClaudeEnv) == "0" && i > 0 && i+1 < len(os.Args) {
		os.Args = slices.Delete(os.Args, i, i+2)
	}
	var err error
	if packageTestdata, err = filepath.Abs("testdata"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for _, name := range []string{"TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			os.Exit(2)
		}
	}
	scratch, err := memoryScratch(memoryRoot, memoryScratchNeed)
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(2)
	}
	code := testwait.Run(m)
	if scratch != "" {
		if err := os.RemoveAll(scratch); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			code = cmp.Or(code, 2)
		}
	}
	os.Exit(code)
}

const memoryRoot = "/dev/shm"

const memoryScratchNeed = 128 << 20

func memoryScratch(root string, need uint64) (string, error) {
	if !memoryMount(root) {
		return "", nil
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(root, &fs) != nil || uint64(fs.Bavail)*uint64(fs.Bsize) < need {
		return "", nil
	}
	dir, err := os.MkdirTemp(root, "claudebridge-test-")
	if err != nil {
		return "", nil
	}
	return dir, os.Setenv("TMPDIR", dir)
}

func memoryMount(root string) bool {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	var options, kind string
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		separator := slices.Index(fields, "-")
		if separator < 6 || separator+1 >= len(fields) || fields[4] != root {
			continue
		}
		options, kind = fields[5], fields[separator+1]
	}
	flags := strings.Split(options, ",")
	return kind == "tmpfs" && slices.Contains(flags, "rw") && !slices.Contains(flags, "noexec")
}

var packageTestdata string

func fakeClaudeCopy(t *testing.T) string {
	t.Helper()
	if err := fakeClaudeCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func fakeClaudeCopyRefusal() error {
	if os.Getenv(fakeClaudeEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a test started it as the fake Claude Code, but it runs the tests: this build of the tests has no TestMain that runs the fake, and a copy started here would run the tests again", fakeClaudeEnv)
	}
	return nil
}

func fakeClaude() int {
	signal.Reset(syscall.SIGTERM)
	record, err := os.OpenFile(os.Getenv("FAKE_CLAUDE_RECORD"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer record.Close()
	fmt.Fprintf(record, "argv %s\n", strings.Join(os.Args[1:], " "))
	recordTranscriptAtStart(record)
	fmt.Fprintf(record, "inbox %s\n", os.Getenv(InboxVariable))
	fmt.Fprintf(record, "inbox-stop %s\n", os.Getenv("LEGION_CLAUDE_INBOX_STOP"))
	fmt.Fprintf(record, "inbox-attempt-rows %s\n", os.Getenv("LEGION_CLAUDE_INBOX_ATTEMPT_ROWS"))
	fmt.Fprintf(record, "pid %d\n", os.Getpid())
	for _, name := range []string{"ANTHROPIC_BASE_URL", "NO_PROXY", "no_proxy"} {
		fmt.Fprintf(record, "env %s=%s\n", name, os.Getenv(name))
	}
	out := json.NewEncoder(os.Stdout)
	var inputUUID string
	var inputPending, inputStarted bool
	emit := func(v any) {
		if row, ok := v.(map[string]any); ok && row["type"] == "command_lifecycle" && row["state"] == "started" && row["command_uuid"] == inputUUID {
			inputStarted = true
		}
		_ = out.Encode(v)
	}
	released := func(name string) {
		path := filepath.Join(filepath.Dir(os.Getenv("FAKE_CLAUDE_RECORD")), name)
		for os.Remove(path) != nil {
			time.Sleep(5 * time.Millisecond)
		}
	}
	assistant := func(blocks ...map[string]any) {
		emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": blocks}})
	}
	text := func(t string) map[string]any { return map[string]any{"type": "text", "text": t} }
	named := func(line map[string]any) map[string]any {
		if inputUUID != "" {
			line["user_message_uuids"] = []string{inputUUID}
			if line["type"] == "result" {
				line["user_message_uuid"] = inputUUID
				inputPending = false
			}
		}
		return line
	}
	result := func(subtype string, isError bool) {
		emit(named(map[string]any{"type": "result", "subtype": subtype, "is_error": isError}))
	}
	failed := func() {
		emit(named(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
			"errors": []string{"API Error: 529 overloaded"}}))
	}
	providerFailed := func(status int) {
		line := named(map[string]any{"type": "result", "subtype": "success", "is_error": true,
			"terminal_reason": "api_error", "errors": []string{"API Error: 529 overloaded"}})
		if status != 0 {
			line["api_error_status"] = status
		}
		emit(line)
	}
	type inputLine struct {
		line []byte
		err  error
	}
	lines := make(chan inputLine)
	go func() {
		reader := bufio.NewReader(os.Stdin)
		for {
			line, err := reader.ReadBytes('\n')
			if err == nil && os.Getenv("FAKE_CLAUDE_READ_AHEAD") != "" {
				fmt.Fprintf(record, "in %s", line)
			}
			lines <- inputLine{line: line, err: err}
			if err != nil {
				return
			}
		}
	}()
	seen := make(map[string]bool)
	read := func() (fakeClaudeInput, error) {
		for {
			var input fakeClaudeInput
			in := <-lines
			if in.err != nil {
				return input, in.err
			}
			if os.Getenv("FAKE_CLAUDE_READ_AHEAD") == "" {
				fmt.Fprintf(record, "in %s", in.line)
			}
			err := json.Unmarshal(in.line, &input)
			if err == nil && input.Type == "user" && input.UUID != "" {
				if seen[input.UUID] {
					fmt.Fprintf(record, "skipped %s\n", input.UUID)
					_ = out.Encode(map[string]any{"type": "user", "message": input.Message, "session_id": "s", "parent_tool_use_id": nil,
						"uuid": input.UUID, "isReplay": true})
					continue
				}
				seen[input.UUID] = true
			}
			if input.Type == "user" {
				inputUUID, inputPending, inputStarted = input.UUID, true, false
			}
			return input, err
		}
	}
	var recordedCommand string
	write := func(line []byte) {
		var frame map[string]any
		if json.Unmarshal(line, &frame) != nil {
			fmt.Fprintf(os.Stdout, "%s\n", line)
			return
		}
		if frame["type"] == "command_lifecycle" {
			if frame["state"] == "started" {
				recordedCommand, _ = frame["command_uuid"].(string)
			} else if frame["command_uuid"] == recordedCommand {
				recordedCommand = ""
			}
		}
		changed := false
		if recordedCommand == "" && inputPending {
			if frame["isReplay"] == true && frame["message"] != nil {
				frame["uuid"], changed = inputUUID, true
				if !inputStarted && inputUUID != "" && os.Getenv("FAKE_CLAUDE_NO_LIFECYCLE") == "" {
					emit(map[string]any{"type": "command_lifecycle", "command_uuid": inputUUID, "state": "started"})
				}
			}
			if frame["type"] == "result" || frame["type"] == "system" && frame["subtype"] == "init" {
				named(frame)
				changed = changed || inputUUID != ""
			}
		}
		if !changed {
			fmt.Fprintf(os.Stdout, "%s\n", line)
			return
		}
		emit(frame)
	}
	burst := func() {
		blocks := make([]map[string]any, 3*framesHighWater)
		for i := range blocks {
			blocks[i] = map[string]any{"type": "tool_use", "name": "Bash"}
		}
		assistant(blocks...)
	}
	stoppable := func(file string, message json.RawMessage) bool {
		return playStopFixture(record, file, message, read, write, released, burst)
	}
	command := os.Getenv("FAKE_CLAUDE_OPEN_COMMAND")
	for {
		msg, err := read()
		if errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil {
			return 3
		}
		if msg.Type == "control_request" {
			switch msg.Request.Subtype {
			case "initialize":
				mode := os.Getenv("FAKE_CLAUDE_INITIALIZE")
				if mode == "hold" || mode == "error" {
					released("initialize")
				}
				switch mode {
				case "error":
					emit(map[string]any{"type": "control_response", "response": map[string]string{
						"subtype": "error", "request_id": msg.RequestID, "error": "fixture initialize refusal"}})
				case "timeout":
				default:
					fakeClaudeReply(write, stopFixture("resume-initialize.jsonl")[0], msg.RequestID)
				}
				if mode == "before-user" {
					released("first-user")
				}
				if command != "" {
					lines := stopFixture("interrupt-command.jsonl")
					write(lines[0])
					emit(map[string]any{"type": "control_request", "request_id": "command-open"})
					if reply, err := read(); err != nil || reply.Response.Subtype != "error" || reply.Response.RequestID != "command-open" {
						return 3
					}
					if command == "idle" {
						released("command-idle")
						for _, line := range lines[2:] {
							write(line)
						}
					}
				}
				if file := os.Getenv("FAKE_CLAUDE_SELF_STARTED"); file == "ends-by-itself" {
					released("self-start")
					emit(map[string]any{"type": "system", "subtype": "init", "session_id": "s"})
					interrupt, err := read()
					if err != nil || !interrupt.isInterrupt() {
						return 3
					}
					fakeClaudeReply(write, stopFixture("interrupt-idle.jsonl")[0], interrupt.RequestID)
					released("stop-result")
					result("success", false)
				} else if file != "" {
					released("self-start")
					if !stoppable(file, nil) {
						return 3
					}
				}
			case "interrupt":
				fakeClaudeReply(write, stopFixture("interrupt-idle.jsonl")[0], msg.RequestID)
			case "cancel_async_message":
				emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success",
					"request_id": msg.RequestID, "response": map[string]any{"cancelled": false}}})
			default:
				return 3
			}
			continue
		}
		var user struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if msg.Type != "user" || json.Unmarshal(msg.Message, &user) != nil || len(user.Content) == 0 {
			return 3
		}
		body := user.Content[0].Text
		if text, ok := strings.CutPrefix(body[strings.LastIndex(body, "\n")+1:], "      body: "); ok && strings.HasPrefix(body, "envoy:\n") && strings.HasPrefix(text, "cancelscript ") {
			body = text
		}
		if strings.HasPrefix(body, "foreign-result-") {
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "queued"})
			if !strings.HasPrefix(body, "foreign-result-queued-") {
				emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "started"})
			}
			interrupt, err := readPastCancels(read, emit)
			if err != nil || !interrupt.isInterrupt() {
				return 3
			}
			fakeClaudeReply(write, stopFixture("interrupt-idle.jsonl")[0], interrupt.RequestID)
			released("foreign-result")
			foreign := map[string]any{"type": "result", "subtype": "success", "num_turns": 1}
			if strings.HasSuffix(body, "-named") {
				foreign["user_message_uuids"] = []string{"other-input"}
			}
			emit(foreign)
			fmt.Fprintln(record, "out foreign-result")
			released("own-result")
			if msg.UUID != "" && strings.HasPrefix(body, "foreign-result-queued-") {
				emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "started"})
			}
			emit(named(map[string]any{"type": "system", "subtype": "init", "session_id": "s"}))
			emit(map[string]any{"type": "user", "isReplay": true, "uuid": msg.UUID, "message": msg.Message})
			result("success", false)
			fmt.Fprintln(record, "out own-result")
			continue
		}
		if spec, ok := strings.CutPrefix(body, "background-first "); ok {
			fields := strings.Fields(spec)
			if len(fields) < 3 || msg.UUID == "" {
				return 3
			}
			stop := len(fields) >= 4 && fields[3] == "stop"
			late := stop && len(fields) == 5 && fields[4] == "late"
			if !late {
				emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "queued"})
			}
			emit(map[string]any{"type": "system", "subtype": "init", "session_id": "s"})
			if stop {
				interrupt, err := readPastCancels(read, emit)
				if err != nil || !interrupt.isInterrupt() {
					return 3
				}
				fakeClaudeReply(write, stopFixture("interrupt-idle.jsonl")[0], interrupt.RequestID)
			}
			if late {
				emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "queued"})
			}
			released("background")
			background := map[string]any{"type": "result", "subtype": "success", "num_turns": 1,
				"origin": map[string]any{"kind": "task-notification"}}
			switch fields[0] {
			case "failure":
				background = map[string]any{"type": "result", "subtype": "success", "is_error": true, "num_turns": 1,
					"terminal_reason": "api_error", "api_error_status": 529, "errors": []string{"background-provider-failure"},
					"user_message_uuids": []string{"background-input"}}
			case "aborted":
				background = map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
					"num_turns": 1, "terminal_reason": "aborted_streaming", "errors": []string{"background-interrupted"},
					"origin": map[string]any{"kind": "task-notification"}}
			}
			emit(background)
			fmt.Fprintln(record, "out background-result")
			released("own")
			if fields[1] == "exit" {
				return 0
			}
			if fields[1] != "queued" {
				emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "started"})
			}
			if fields[1] == "runs" || fields[1] == "runs-529" {
				emit(named(map[string]any{"type": "system", "subtype": "init", "session_id": "s"}))
				emit(map[string]any{"type": "user", "isReplay": true, "uuid": msg.UUID, "message": msg.Message})
				assistant(text("ran"))
				if fields[1] == "runs-529" {
					providerFailed(529)
				} else {
					result("success", false)
				}
			}
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": fields[2]})
			fmt.Fprintln(record, "out own-final")
			continue
		}
		if title, ok := strings.CutPrefix(body, "/rename "); ok {
			if os.Getenv("FAKE_CLAUDE_HOLD_SEED") != "" {
				released("seed")
			}
			assistant(text("Session renamed to: " + title))
			result("success", false)
			continue
		}
		if file, ok := strings.CutPrefix(body, "replay "); ok {
			replay(record, file, write)
			continue
		}
		if spec, ok := strings.CutPrefix(body, "script "); ok {
			if !playScript(spec, msg, emit, released, read) {
				return 3
			}
			continue
		}
		if spec, ok := strings.CutPrefix(body, "cancelscript "); ok {
			if !playCancelScript(spec, msg, emit, released, read) {
				return 3
			}
			continue
		}
		if rest, ok := strings.CutPrefix(body, "stoppable "); ok {
			file, words, unechoed := strings.Cut(rest, " ")
			message := msg.Message
			if unechoed {
				message = nil
			}
			if strings.Contains(words, "<local-command-stdout>") || strings.Contains(words, "<bash-stdout>") {
				if err := appendTranscriptRow(msg.UUID, msg.Message); err != nil {
					fmt.Fprintln(record, "transcript", err)
					return 3
				}
			}
			if !stoppable(file, message) {
				return 3
			}
			continue
		}
		if body == "stop-no-init" {
			interrupt, err := read()
			if err != nil || !interrupt.isInterrupt() {
				return 3
			}
			fakeClaudeReply(write, stopFixture("interrupt-idle.jsonl")[0], interrupt.RequestID)
			released("stop-result")
			result("success", false)
			continue
		}
		lifecycle := msg.UUID != "" && os.Getenv("FAKE_CLAUDE_NO_LIFECYCLE") == ""
		if lifecycle {
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "queued"})
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "started"})
		}
		init := map[string]any{"type": "system", "subtype": "init", "session_id": "s"}
		if msg.UUID != "" {
			init["user_message_uuids"] = []string{msg.UUID}
		}
		if body == "stop-provider" {
			init["model"] = "claude-haiku-4-5"
		}
		emit(init)
		if name, ok := strings.CutPrefix(body, "held "); ok {
			released(name)
		}
		if body == "die" {
			return 0
		}
		uuid := msg.UUID
		if uuid == "" {
			uuid = "u"
		}
		switch {
		case strings.Contains(body, "<local-command-stdout>") || strings.Contains(body, "<bash-stdout>"):
			if err := appendTranscriptRow(uuid, msg.Message); err != nil {
				fmt.Fprintln(record, "transcript", err)
				return 3
			}
		case strings.HasPrefix(body, "dropped "):
		default:
			if msg.UUID != "" {
				appendTakenRow(uuid, msg.Message)
			}
			emit(map[string]any{"type": "user", "message": msg.Message, "session_id": "s", "parent_tool_use_id": nil,
				"uuid": uuid, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "isReplay": true})
		}
		switch {
		case body == "handoff ok":
			assistant(map[string]any{"type": "tool_use", "id": "tu1", "name": "mcp__legion__legion", "input": map[string]any{"op": "handoff_complete", "summary": "s"}})
			emit(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu1"}}}})
			assistant(text("completed"))
		case body == "stop-backpressure":
			burst()
			released("stop-result")
			result("success", false)
			fmt.Fprintln(record, "out natural result")
			continue
		case body == "stop-split-result":
			burst()
			released("stop-result")
			line, _ := json.Marshal(map[string]any{"type": "result", "subtype": "success", "is_error": false})
			_, _ = os.Stdout.Write(line[:len(line)/2])
			fmt.Fprintln(record, "out half a result")
			released("result-end")
			_, _ = os.Stdout.Write(append(line[len(line)/2:], '\n'))
			continue
		case body == "stop-provider":
			interrupt, err := read()
			if err != nil || !interrupt.isInterrupt() {
				return 3
			}
			fakeClaudeReply(write, stopFixture("interrupt-idle.jsonl")[0], interrupt.RequestID)
			released("stop-result")
			providerFailed(529)
			continue
		case strings.HasPrefix(body, "say "):
			assistant(text(strings.TrimPrefix(body, "say ")))
		case strings.HasPrefix(body, "models "):
			for _, model := range strings.Fields(strings.TrimPrefix(body, "models ")) {
				emit(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "model": model,
					"content": []map[string]any{text("answered")}}})
			}
		case strings.HasPrefix(body, "subagent "):
			models := strings.Fields(strings.TrimPrefix(body, "subagent "))
			emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "model": models[0],
				"content": []map[string]any{{"type": "tool_use", "id": "tu-agent", "name": "Agent", "input": map[string]any{"prompt": "look"}}}}})
			emit(map[string]any{"type": "assistant", "parent_tool_use_id": "tu-agent", "message": map[string]any{"role": "assistant", "model": models[1],
				"content": []map[string]any{text("the subagent's answer")}}})
			emit(map[string]any{"type": "user", "parent_tool_use_id": nil, "message": map[string]any{"role": "user", "content": []map[string]any{
				{"type": "tool_result", "tool_use_id": "tu-agent"}}}})
			emit(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{"role": "assistant", "model": models[0],
				"content": []map[string]any{text("answered")}}})
		case strings.HasPrefix(body, "api-error-529 "):
			assistant(text(strings.TrimPrefix(body, "api-error-529 ")))
			providerFailed(529)
			continue
		case strings.HasPrefix(body, "refusal "):
			assistant(text(strings.TrimPrefix(body, "refusal ")))
			providerFailed(0)
			continue
		case strings.HasPrefix(body, "fail "):
			assistant(text(strings.TrimPrefix(body, "fail ")))
			failed()
			continue
		case body == "max-turns":
			emit(map[string]any{"type": "result", "subtype": "error_max_turns", "is_error": true,
				"terminal_reason": "api_error", "errors": []string{"Reached max turns (30)"}})
			continue
		case strings.HasPrefix(body, "maxturns "):
			assistant(text(strings.TrimPrefix(body, "maxturns ")))
			emit(map[string]any{"type": "result", "subtype": "error_max_turns", "is_error": true,
				"errors": []string{"reached the maximum number of turns"}})
			continue
		case strings.HasPrefix(body, "fail-when "):
			released(strings.TrimPrefix(body, "fail-when "))
			assistant(text("trying"))
			providerFailed(529)
			continue
		case strings.HasPrefix(body, "wait "):
			released(strings.TrimPrefix(body, "wait "))
			assistant(text("done"))
		default:
			assistant(text("done"))
		}
		result("success", false)
		if lifecycle {
			emit(map[string]any{"type": "command_lifecycle", "command_uuid": msg.UUID, "state": "completed"})
		}
	}
}

func fakeTranscript() string {
	return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl")
}

func recordTranscriptAtStart(record io.Writer) {
	if info, err := os.Stat(fakeTranscript()); err != nil || !info.Mode().IsRegular() {
		return
	}
	data, err := os.ReadFile(fakeTranscript())
	if err != nil {
		return
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var row struct {
			UUID       string `json:"uuid"`
			ParentUUID string `json:"parentUuid"`
			Legion     struct {
				Row string `json:"row"`
			} `json:"legion"`
		}
		if json.Unmarshal(line, &row) == nil && row.UUID != "" {
			fmt.Fprintf(record, "transcript-at-start %s %s %s\n", row.UUID, cmp.Or(row.ParentUUID, "-"), cmp.Or(row.Legion.Row, "-"))
		}
	}
}

func appendTranscriptRow(uuid string, message json.RawMessage) error {
	path := fakeTranscript()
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

func appendTakenRow(uuid string, message json.RawMessage) {
	if info, err := os.Stat(fakeTranscript()); err == nil && !info.Mode().IsRegular() {
		return
	}
	_ = appendTranscriptRow(uuid, message)
}

type fakeClaudeInput struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	UUID      string          `json:"uuid"`
	Message   json.RawMessage `json:"message"`
	Request   struct {
		Subtype     string `json:"subtype"`
		MessageUUID string `json:"message_uuid"`
	} `json:"request"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
	} `json:"response"`
}

func (in fakeClaudeInput) isInterrupt() bool {
	return in.Type == "control_request" && in.Request.Subtype == "interrupt" && in.RequestID != ""
}

func readPastCancels(read func() (fakeClaudeInput, error), emit func(any)) (fakeClaudeInput, error) {
	input, err := read()
	for err == nil && input.Type == "control_request" && input.Request.Subtype == "cancel_async_message" {
		emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success",
			"request_id": input.RequestID, "response": map[string]any{"cancelled": false}}})
		input, err = read()
	}
	return input, err
}

const fakeClaudeTestdataEnv = "FAKE_CLAUDE_TESTDATA"

func stopFixture(name string) [][]byte {
	dir := os.Getenv(fakeClaudeTestdataEnv)
	if dir == "" {
		dir = "testdata"
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		panic(err)
	}
	return bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
}

func fakeClaudeReply(write func([]byte), line []byte, id string) {
	var reply struct {
		Type     string                     `json:"type"`
		Response map[string]json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(line, &reply); err != nil {
		panic(err)
	}
	reply.Response["request_id"], _ = json.Marshal(id)
	raw, _ := json.Marshal(reply)
	write(raw)
}

func playStopFixture(record *os.File, file string, message json.RawMessage, read func() (fakeClaudeInput, error),
	write func([]byte), release func(string), burst func()) bool {
	lines := stopFixture(file)
	if file == "resume-initialize.jsonl" {
		lines = lines[1:]
	}
	if os.Getenv("FAKE_CLAUDE_OPEN_COMMAND") != "" {
		command := stopFixture("interrupt-command.jsonl")
		lines = append(command[1:], lines[1:]...)
	}
	isControl := func(line []byte) bool { return bytes.Contains(line, []byte(`"type":"control_response"`)) }
	readInterrupt := func() (fakeClaudeInput, error) {
		for {
			msg, err := read()
			if err != nil || msg.Type != "control_request" || msg.Request.Subtype != "cancel_async_message" {
				return msg, err
			}
			raw, _ := json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success",
				"request_id": msg.RequestID, "response": map[string]any{"cancelled": false}}})
			write(raw)
		}
	}
	var requestID string
	for i, line := range lines {
		switch {
		case isControl(line):
			if requestID == "" {
				if os.Getenv("FAKE_CLAUDE_STOP_BURST") != "" {
					burst()
				}
				msg, err := readInterrupt()
				if err != nil || !msg.isInterrupt() {
					fmt.Fprintf(record, "expected interrupt, read %+v (%v)\n", msg, err)
					return false
				}
				requestID = msg.RequestID
			}
			fakeClaudeReply(write, line, requestID)
			requestID = ""
			if os.Getenv("FAKE_CLAUDE_CONTROL_ON_STOP") != "" {
				write([]byte(`{"type":"control_request","request_id":"tool-check","request":{"subtype":"can_use_tool"}}`))
				reply, err := read()
				if err != nil || reply.Response.Subtype != "error" || reply.Response.RequestID != "tool-check" {
					return false
				}
			}
		case bytes.Contains(line, []byte(`"type":"result"`)) && i >= len(lines)-2:
			if i+1 < len(lines) && isControl(lines[i+1]) {
				msg, err := readInterrupt()
				if err != nil || !msg.isInterrupt() {
					fmt.Fprintf(record, "expected second interrupt, read %+v (%v)\n", msg, err)
					return false
				}
				requestID = msg.RequestID
			}
			release("stop-result")
			write(line)
		case bytes.Contains(line, []byte(`"isReplay":true`)) && len(message) > 0:
			raw, _ := json.Marshal(map[string]any{"type": "user", "isReplay": true, "message": message})
			write(raw)
		default:
			if file == "interrupt-dropped-before-init.jsonl" && bytes.Contains(line, []byte(`"subtype":"init"`)) {
				release("stop-init")
			}
			write(line)
			if bytes.Contains(line, []byte(`"state":"cancelled"`)) {
				write([]byte(`{"type":"control_request","request_id":"command-result"}`))
				reply, err := read()
				if err != nil || reply.Response.Subtype != "error" || reply.Response.RequestID != "command-result" {
					return false
				}
			}
		}
	}
	return true
}

func replay(record *os.File, file string, write func([]byte)) {
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		fmt.Fprintln(record, "replay", err)
		return
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	for i, line := range lines {
		if i == len(lines)-1 && !waitForGate(record) {
			return
		}
		write(line)
	}
}

func waitForGate(record *os.File) bool {
	gate := os.Getenv(fakeClaudeGateEnv)
	if gate == "" {
		return true
	}
	deadline, err := time.Parse(time.RFC3339Nano, os.Getenv(fakeClaudeGateDeadlineEnv))
	if err != nil {
		fmt.Fprintln(record, "the gate has no deadline:", err)
		return false
	}
	for time.Now().Before(deadline) {
		if _, err := os.Stat(gate); err == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Fprintln(record, "the gate never opened")
	return false
}

type rig struct {
	t             *testing.T
	daemon        *io.PipeWriter
	frames        chan map[string]any
	record        string
	log           *lockedBuffer
	gate          string
	done          chan int
	stopped       context.CancelFunc
	read, closing chan struct{}
	mu            sync.Mutex
	failures      []string
}

func newRig(t *testing.T, args ...string) *rig {
	t.Helper()
	return newRigWithEnv(t, nil, args...)
}

func newRigWithEnv(t *testing.T, extra []string, args ...string) *rig {
	t.Helper()
	return startRig(t, extra, nil, args...)
}

func newRigOn(t *testing.T, clock Clock, args ...string) *rig {
	t.Helper()
	return startRig(t, nil, clock, args...)
}

func startRig(t *testing.T, extra []string, clock Clock, args ...string) *rig {
	t.Helper()
	return startRigWith(t, extra, clock, nil, args...)
}

func startRigWith(t *testing.T, extra []string, clock Clock, configure func(*Config), args ...string) *rig {
	t.Helper()
	dir := t.TempDir()
	record, gate := filepath.Join(dir, "record"), filepath.Join(dir, "gate")
	argv := append([]string{fakeClaudeCopy(t)}, args...)
	env := append(rigEnviron(), fakeClaudeEnv+"=1", "FAKE_CLAUDE_RECORD="+record, fakeClaudeGateEnv+"="+gate, fakeClaudeTestdataEnv+"="+packageTestdata,
		fakeClaudeGateDeadlineEnv+"="+time.Now().Add(gateWait(t)).Format(time.RFC3339Nano),
		"CLAUDE_CONFIG_DIR="+dir, "LEGION_ROLE=implementer", "LEGION_ISSUE=ACME-7")
	for _, name := range providerSwitches {
		env = append(env, name+"=")
	}
	env = append(env, extra...)
	cfg, err := Configure(argv, env)
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	logged := &lockedBuffer{}
	cfg.Stdin, cfg.Stdout, cfg.Log, cfg.Clock = inR, outW, logged, clock
	cfg.TempDir = testtmp.Dir(t, InboxLongestPath)
	if configure != nil {
		configure(&cfg)
	}
	r := &rig{t: t, daemon: inW, frames: make(chan map[string]any, 100), record: record, gate: gate,
		log: logged, done: make(chan int, 1), read: make(chan struct{}), closing: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r.stopped = cancel
	go func() {
		defer close(r.read)
		defer func() { _, _ = io.Copy(io.Discard, outR) }()
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(nil, 1<<20)
		var chunks shimwire.Reassembler
		for scanner.Scan() {
			var frame map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
				r.failed("the bridge wrote a line that is not JSON: %q", scanner.Text())
				continue
			}
			if frame["type"] == "rpc_chunk" {
				var chunk shimwire.RPCChunk
				if err := json.Unmarshal(scanner.Bytes(), &chunk); err != nil {
					r.failed("decode shim chunk: %v", err)
					return
				}
				whole, err := chunks.Push(chunk)
				if err != nil {
					r.failed("reassemble shim frame: %v", err)
					return
				}
				if whole == nil {
					continue
				}
				if err := json.Unmarshal(whole, &frame); err != nil {
					r.failed("decode reassembled shim frame: %v", err)
					return
				}
			}
			select {
			case r.frames <- frame:
			case <-r.closing:
			}
		}
		if err := scanner.Err(); err != nil {
			r.failed("read shim frames: %v", err)
		}
	}()
	go func() {
		code, err := Run(ctx, cfg)
		if err != nil {
			r.failed("Run: %v", err)
		}
		_ = outW.Close()
		r.done <- code
	}()
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		close(r.closing)
		wait := rigWait(t)
		bound := time.After(wait)
		select {
		case <-r.done:
			select {
			case <-r.read:
			case <-bound:
				t.Errorf("the bridge ended, but its output was not read to its end within %s of its stop", wait)
			}
		case <-bound:
			t.Errorf("the bridge did not end within %s of its stop; the bridge logged:\n%s", wait, r.log)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, failure := range r.failures {
			t.Error(failure)
		}
	})
	return r
}

func (r *rig) failed(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func rigEnviron() []string {
	return slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return name == "LEGION_DAEMON_URL" || name == "LEGION_BOOT_TOKEN_FILE" || name == "LEGION_GENERATION"
	})
}

func (r *rig) send(frame shimwire.Frame) {
	r.t.Helper()
	line, err := json.Marshal(frame)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.daemon.Write(append(line, '\n')); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) nextRaw() map[string]any {
	r.t.Helper()
	wait := rigWait(r.t)
	select {
	case frame := <-r.frames:
		return frame
	case <-time.After(wait):
		r.t.Fatalf("the bridge wrote nothing within %s; the bridge logged:\n%s", wait, r.log)
		return nil
	}
}

func (r *rig) nextWithSummaries() map[string]any {
	r.t.Helper()
	for {
		if frame := r.nextRaw(); !namesAModel(frame) {
			return frame
		}
	}
}

func (r *rig) next() map[string]any {
	r.t.Helper()
	for {
		if frame := r.nextWithSummaries(); frame["type"] != "tool_execution_start" {
			return frame
		}
	}
}

func answerFrame(frame map[string]any) bool {
	message, _ := frame["message"].(map[string]any)
	_, named := message["model"]
	return frame["type"] == "message_end" && named
}

func namesAModel(frame map[string]any) bool {
	return answerFrame(frame) || frame["type"] == "legion_set_model"
}

func (r *rig) expect(typ string, want map[string]any) map[string]any {
	r.t.Helper()
	frame := r.next()
	if frame["type"] != typ {
		r.t.Fatalf("got %v, want a %s frame", frame, typ)
	}
	for k, v := range want {
		if frame[k] != v {
			r.t.Fatalf("got %v, want %s %v", frame, k, v)
		}
	}
	return frame
}

func (r *rig) quiet() {
	r.t.Helper()
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case frame := <-r.frames:
			if !namesAModel(frame) {
				r.t.Fatalf("got %v, want no frame", frame)
			}
		case <-deadline:
			return
		}
	}
}

func (r *rig) open() {
	r.t.Helper()
	if err := os.WriteFile(r.gate, nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) recorded() string {
	raw, _ := os.ReadFile(r.record)
	return string(raw)
}

func (r *rig) waitFor(what string, holds func() bool) {
	r.t.Helper()
	wait := rigWait(r.t)
	if !testwait.Holds(wait, 5*time.Millisecond, holds) {
		r.t.Fatalf("waited %s for %s; the bridge logged:\n%s\nClaude Code recorded:\n%s", wait, what, r.log, r.recorded())
	}
}

func (r *rig) logged(text string) {
	r.t.Helper()
	r.waitFor("the log line "+strconv.Quote(text), func() bool { return strings.Contains(r.log.String(), text) })
}

func (r *rig) queued(id string) {
	r.t.Helper()
	r.logged("Envoy delivery " + id + " waits for the next step")
	r.logged("bytes of the native transcript in")
}

func (r *rig) release(name string) {
	r.t.Helper()
	path := filepath.Join(filepath.Dir(r.record), name)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.waitFor("Claude Code to take the release "+name, func() bool {
		_, err := os.Stat(path)
		return errors.Is(err, os.ErrNotExist)
	})
}

type inboxClient struct {
	t       *testing.T
	conn    net.Conn
	answers *bufio.Reader
	log     *lockedBuffer
}

func (r *rig) dialInbox() *inboxClient {
	r.t.Helper()
	r.waitFor("Claude Code to start", func() bool { return strings.Contains(r.recorded(), "\ninbox /") })
	conn, err := net.Dial("unix", inboxPathOf(r.t, r))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = conn.Close() })
	return &inboxClient{t: r.t, conn: conn, answers: bufio.NewReader(conn), log: r.log}
}

func (c *inboxClient) deliver(id, content string) {
	c.t.Helper()
	c.deliverBlocks(id, content, nil)
}

func (c *inboxClient) deliverBlocks(id, content string, blocks []json.RawMessage) {
	c.t.Helper()
	c.writeLine(InboxDelivery{ID: id, Content: content, Blocks: blocks})
}

func (c *inboxClient) answer() InboxAnswer {
	c.t.Helper()
	var answer InboxAnswer
	c.readLine(&answer)
	return answer
}

func (c *inboxClient) writeLine(v any) {
	c.t.Helper()
	if err := json.NewEncoder(c.conn).Encode(v); err != nil {
		c.t.Fatal(err)
	}
}

func (c *inboxClient) readLine(v any) {
	c.t.Helper()
	wait := rigWait(c.t)
	if err := c.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		c.t.Fatal(err)
	}
	line, err := c.answers.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("inbox read %q within %s: %v; the bridge logged:\n%s", line, wait, err, c.log)
	}
	if err := json.Unmarshal(line, v); err != nil {
		c.t.Fatalf("inbox answered %q: %v", line, err)
	}
}

func (c *inboxClient) noAnswer() {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		c.t.Fatal(err)
	}
	line, err := c.answers.ReadBytes('\n')
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() || len(line) > 0 {
		c.t.Fatalf("the inbox answered %q, %v; want no answer yet", line, err)
	}
}

func (r *rig) prompt(id, message string) {
	r.t.Helper()
	r.send(shimwire.Prompt{ID: id, DeliveryID: "d-" + id, Message: message})
	r.expect("response", map[string]any{"id": id, "command": "prompt", "success": true})
}

func (r *rig) state(id string) bool {
	r.t.Helper()
	r.send(shimwire.GetState{ID: id})
	frame := r.expect("response", map[string]any{"id": id, "command": "get_state", "success": true})
	return frame["data"].(map[string]any)["isStreaming"].(bool)
}

const sessionID = "11111111-2222-4333-8444-555555555555"

func TestAFreshSessionIsSeededBeforeTheDaemonsFirstPrompt(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--session-id", sessionID)
	r.send(shimwire.NegotiateProtocol{ID: "n1", ProtocolVersion: 2})
	r.expect("response", map[string]any{"id": "n1", "command": "negotiate_protocol", "success": true})
	r.prompt("p1", "say hello WAITING")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	lines := strings.Split(r.recorded(), "\n")
	var inputs []string
	for _, line := range lines {
		if body, ok := strings.CutPrefix(line, "in "); ok {
			inputs = append(inputs, body)
		}
	}
	if len(inputs) < 2 || !strings.Contains(inputs[0], `"text":"/rename Legion implementer · ACME-7"`) || !strings.Contains(inputs[1], "say hello") {
		t.Fatalf("Claude Code read %q, want the seed and then the prompt", inputs)
	}
	if path := inboxPathOf(t, r); !strings.HasSuffix(path, "/inbox.sock") {
		t.Errorf("Claude Code was told the inbox %q", path)
	}
}

func TestAResumedSessionIsNotSeeded(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "say WAITING for CI")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	if strings.Contains(r.recorded(), "/rename") {
		t.Fatalf("a resumed session was seeded: %s", r.recorded())
	}
}

func TestATurnIsOneUserMessageWhenTheHandoffSucceeds(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	if r.state("g1") {
		t.Fatal("isStreaming before any turn")
	}
	r.prompt("p1", "handoff ok")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	if strings.Count(r.recorded(), `"type":"user"`) != 1 {
		t.Errorf("a turn was more than one user message: %s", r.recorded())
	}
}

func TestAPromptDuringATurnIsRefusedBusy(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundDuringPrompt)
	r.expect("agent_start", nil)
	if !r.state("g1") {
		t.Error("isStreaming during the turn is false")
	}
	r.prompt("p2", "say again")
	refusal := r.expect("response", map[string]any{"id": "p2", "command": "prompt", "success": false})
	if refusal["error"] != busyWords || refusal["code"] != shimwire.CodeSessionBusy {
		t.Errorf("the refusal %q with code %v is not the bridge's busy refusal %q with code %q", refusal["error"],
			refusal["code"], busyWords, shimwire.CodeSessionBusy)
	}
	r.open()
	r.expect("agent_end", nil)
	if strings.Contains(r.recorded(), "say again") {
		t.Errorf("Claude Code read the refused prompt: %s", r.recorded())
	}
}

func TestAFailedStepIsOhMyPisFailedMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "fail WAITING on the provider")
	r.expect("agent_start", nil)
	frame := r.expect("message_end", nil)
	message, _ := frame["message"].(map[string]any)
	if message["role"] != "assistant" || message["stopReason"] != "error" {
		t.Fatalf("the failed step's message is %v, want an assistant message with stopReason error", frame)
	}
	if got, _ := message["errorMessage"].(string); !strings.Contains(got, "error_during_execution") ||
		!strings.Contains(got, "API Error: 529 overloaded") {
		t.Errorf("errorMessage %q names neither the result's subtype nor its error", got)
	}
	r.expect("agent_end", nil)
}

func TestOnlyAProviderFailureFillsThePromptResultsError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		script  string
		errored bool
		status  any
	}{
		{name: "a provider failure with a status", script: "api-error-529 WAITING on the provider",
			errored: true, status: float64(529)},
		{name: "a content filter's refusal, which names none", script: "refusal WAITING on the provider",
			errored: true, status: nil},
		{name: "a turn a tool failed in", script: "fail WAITING on the provider"},
		{name: "a turn Claude Code's own limit ended", script: "max-turns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, "-p", "--resume", sessionID)
			r.prompt("p1", tc.script)
			r.expect("agent_start", nil)
			r.expect("message_end", nil)
			r.expect("agent_end", nil)
			frame := r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
			if frame["status"] != "error" {
				t.Fatalf("the failed turn's status is %v, want error", frame["status"])
			}
			failure, _ := frame["error"].(map[string]any)
			if !tc.errored {
				if failure != nil {
					t.Fatalf("the turn's prompt_result carries %v, want no error object: the daemon retires the task on it", failure)
				}
				return
			}
			if failure == nil {
				t.Fatalf("the failed turn's prompt_result is %v, want an error object", frame)
			}
			if got, _ := failure["message"].(string); !strings.Contains(got, "API Error: 529 overloaded") {
				t.Errorf("the error's message %q is not Claude Code's own words", got)
			}
			if failure["retryable"] != false {
				t.Errorf("retryable = %v, want false", failure["retryable"])
			}
			if failure["httpStatus"] != tc.status {
				t.Errorf("httpStatus = %v, want %v", failure["httpStatus"], tc.status)
			}
		})
	}
}

func TestEnvoyDeliveriesBecomeUserTurns(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "say WAITING on the CI")
	r.logged("Envoy delivery ev1 waits for the next step")
	r.release("r1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v", answer)
	}
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true, "status": "completed"})
	if recorded := r.recorded(); !strings.Contains(recorded, `"text":"say WAITING on the CI"`) {
		t.Fatalf("the delivery was not a user message: %s", recorded)
	}

	inbox.deliver("ev2", "say WAITING still")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev2", OK: true}) {
		t.Fatalf("the inbox answered %+v", answer)
	}
	r.logged("Envoy delivery ev2 starts a turn")
	if _, err := inbox.conn.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if answer := inbox.answer(); answer.OK || !strings.Contains(answer.Error, "an id and content") {
		t.Errorf("a malformed delivery was answered %+v", answer)
	}
}

func TestTheInboxAnswersOnceClaudeCodeTakesTheDelivery(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "held h1")
	r.expect("agent_start", nil)
	r.waitFor("Claude Code to read the delivery", func() bool { return strings.Contains(r.recorded(), `"text":"held h1"`) })
	inbox.noAnswer()
	r.release("h1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v", answer)
	}
	r.expect("agent_end", nil)
}

func TestDeliveriesQueuedInATurnAreAnsweredAsEachIsTaken(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "wait d1")
	inbox.deliver("ev2", "wait d2")
	r.logged("Envoy delivery ev1 waits for the next step")
	r.logged("Envoy delivery ev2 waits for the next step")
	inbox.noAnswer()
	r.release("r1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want ev1 taken", answer)
	}
	inbox.noAnswer()
	r.release("d1")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev2", OK: true}) {
		t.Fatalf("the inbox answered %+v, want ev2 taken", answer)
	}
	r.release("d2")
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.quiet()
}

func TestADeliveryClaudeCodeNeverTakesIsAnsweredWithAnError(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "wait r1")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "die")
	inbox.deliver("ev2", "say never")
	r.logged("Envoy delivery ev1 waits for the next step")
	r.logged("Envoy delivery ev2 waits for the next step")
	r.release("r1")
	for _, id := range []string{"ev1", "ev2"} {
		if answer := inbox.answer(); answer != (InboxAnswer{ID: id, Error: "Claude Code has exited"}) {
			t.Fatalf("the inbox answered %+v, want %s refused: Claude Code has exited", answer, id)
		}
	}
}

func TestAPromptsEchoAnswersNoDelivery(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "held same")
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "held same")
	r.logged("Envoy delivery ev1 waits for the next step")
	r.release("same")
	inbox.noAnswer()
	r.release("same")
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v", answer)
	}
	r.expect("agent_end", nil)
}

const (
	backgroundTurn         = "replay background-turn.jsonl"
	backgroundDuringPrompt = "replay background-during-prompt.jsonl"
)

func TestATurnClaudeCodeStartsByItselfIsATurnOfTheDaemons(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundTurn)
	r.open()
	var types []string
	for ends := 0; ends < 2; {
		frame := r.nextWithSummaries()
		typ, _ := frame["type"].(string)
		types = append(types, typ)
		if typ == "agent_end" {
			ends++
		}
	}
	want := []string{"agent_start", "tool_execution_start", "agent_end", "prompt_result", "agent_start", "agent_end"}
	if !slices.Equal(types, want) {
		t.Fatalf("the daemon saw %q, want %q", types, want)
	}
	r.quiet()
}

func TestTheBridgeNamesClaudesModel(t *testing.T) {
	t.Parallel()
	framesUntilResult := func(r *rig) []map[string]any {
		var frames []map[string]any
		for {
			frame := r.nextRaw()
			frames = append(frames, frame)
			if frame["type"] == "prompt_result" {
				return frames
			}
		}
	}

	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundTurn)
	answers := 0
	for _, frame := range framesUntilResult(r) {
		if frame["type"] != "message_end" {
			continue
		}
		message, _ := frame["message"].(map[string]any)
		if message["role"] != "assistant" || message["provider"] != "anthropic" || message["model"] != "claude-sonnet-4-5" {
			t.Fatalf("the bridge wrote %v, want a message_end naming anthropic's claude-sonnet-4-5", frame)
		}
		answers++
	}
	if answers == 0 {
		t.Fatal("the turn the model answered wrote no message_end naming its model")
	}

	changed := newRig(t, "-p", "--resume", sessionID)
	changed.prompt("p1", "models claude-first-1 claude-second-2")
	var named []any
	for _, frame := range framesUntilResult(changed) {
		if answerFrame(frame) {
			message, _ := frame["message"].(map[string]any)
			named = append(named, message["model"])
		}
	}
	if want := []any{"claude-first-1", "claude-second-2"}; !slices.Equal(named, want) {
		t.Fatalf("a turn two models answered in names %v, want %v: each message names the model that wrote it", named, want)
	}

	parent := newRig(t, "-p", "--resume", sessionID)
	parent.prompt("p1", "subagent claude-sonnet-5 claude-haiku-4-5")
	named = nil
	for _, frame := range framesUntilResult(parent) {
		if answerFrame(frame) {
			message, _ := frame["message"].(map[string]any)
			named = append(named, message["model"])
		}
	}
	if want := []any{"claude-sonnet-5", "claude-sonnet-5"}; !slices.Equal(named, want) {
		t.Fatalf("a turn whose model called a subagent on claude-haiku-4-5 names %v, want %v: a subagent's message is no answer of the worker's", named, want)
	}

	failed := newRig(t, "-p", "--resume", sessionID)
	failed.prompt("p1", "replay api-error-429.jsonl")
	failed.open()
	for _, frame := range framesUntilResult(failed) {
		message, _ := frame["message"].(map[string]any)
		if frame["type"] == "message_end" && message["model"] != nil {
			t.Fatalf("the turn no model answered wrote %v, want no message_end naming a model", frame)
		}
	}
}

func TestABackgroundTaskFinishingDuringATurnDoesNotEndIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundDuringPrompt)
	r.expect("agent_start", nil)
	for i := range 2 {
		frame := r.nextWithSummaries()
		if frame["type"] != "tool_execution_start" {
			t.Fatalf("got %v, want tool call %d of the turn", frame, i+1)
		}
	}
	r.quiet()
	r.open()
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.quiet()
}

func TestAPromptDuringAClaudeStartedTurnIsRefusedBusy(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundTurn)
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.expect("agent_start", nil)
	if !r.state("g1") {
		t.Error("isStreaming during the turn Claude Code started is false")
	}
	r.prompt("p2", "say again")
	refusal := r.expect("response", map[string]any{"id": "p2", "command": "prompt", "success": false})
	if refusal["error"] != busyWords || refusal["code"] != shimwire.CodeSessionBusy {
		t.Errorf("the refusal %q with code %v is not the bridge's busy refusal %q with code %q", refusal["error"],
			refusal["code"], busyWords, shimwire.CodeSessionBusy)
	}
	r.open()
	r.expect("agent_end", nil)
	r.quiet()
	if strings.Contains(r.recorded(), "say again") {
		t.Errorf("Claude Code read the refused prompt: %s", r.recorded())
	}
}

func TestAnEnvoyDeliveryDuringAClaudeStartedTurnFollowsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundTurn)
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev9", "say the CI is green")
	r.logged("Envoy delivery ev9 waits for the next step")
	inbox.noAnswer()
	if strings.Contains(r.recorded(), "the CI is green") {
		t.Errorf("the delivery reached Claude Code during the turn it started: %s", r.recorded())
	}
	r.quiet()
	r.open()
	r.expect("agent_end", nil)
	r.expect("agent_start", nil)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev9", OK: true}) {
		t.Fatalf("the inbox answered %+v", answer)
	}
	r.expect("agent_end", nil)
	if !strings.Contains(r.recorded(), `"text":"say the CI is green"`) {
		t.Errorf("the delivery was no user message: %s", r.recorded())
	}
}

const (
	commandBlock           = "replay command-block.jsonl"
	commandBlockInTurn     = "replay command-block-in-turn.jsonl"
	commandBlockUnstarted  = "replay command-block-unstarted.jsonl"
	commandBlockUnfinished = "replay command-block-unfinished.jsonl"
)

func TestACommandsBlockBetweenTurnsIsNoTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", commandBlock)
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.quiet()
	r.open()
	r.quiet()
	r.logged("ignoring the init of the command Claude Code is running")
	r.logged("ignoring the success result of the command Claude Code is running")
}

func TestACommandsBlockInsideATurnEndsNoStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", commandBlockInTurn)
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "say the CI is green")
	r.logged("Envoy delivery ev1 waits for the next step")
	inbox.noAnswer()
	r.quiet()
	r.open()
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want the delivery taken by the step the turn's own result started", answer)
	}
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.quiet()
	r.logged("ignoring the success result of the command Claude Code is running")
}

func TestATornCommandBlockLeavesALaterTurnWorking(t *testing.T) {
	t.Parallel()
	for _, torn := range []struct{ name, stream string }{
		{"a completed row for a command that never started", commandBlockUnstarted},
		{"a started row whose completed never came", commandBlockUnfinished},
	} {
		t.Run(torn.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, "-p", "--resume", sessionID)
			r.prompt("p1", torn.stream)
			r.expect("agent_start", nil)
			r.expect("agent_end", nil)
			r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
			r.open()
			r.quiet()
			r.prompt("p2", "say the torn block cost nothing")
			r.expect("agent_start", nil)
			r.expect("agent_end", nil)
			r.expect("prompt_result", map[string]any{"id": "p2", "agentInvoked": true})
		})
	}
}

func TestACommandStillRunningEndsNoStepTheBridgeStarted(t *testing.T) {
	t.Parallel()
	t.Run("an Envoy delivery arrives inside the block", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", commandBlockUnfinished)
		r.expect("agent_start", nil)
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
		r.logged("ignoring the init of the command Claude Code is running")
		inbox := r.dialInbox()
		inbox.deliver("ev1", "held h1")
		r.expect("agent_start", nil)
		inbox.noAnswer()
		r.open()
		inbox.noAnswer()
		r.quiet()
		r.logged("ignoring the success result of the command Claude Code is running")
		r.release("h1")
		if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
			t.Fatalf("the inbox answered %+v, want the delivery taken by the turn begun inside the block", answer)
		}
		r.expect("agent_end", nil)
		r.quiet()
	})
	t.Run("the daemon's prompt arrives inside the block", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", commandBlockUnfinished)
		r.expect("agent_start", nil)
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
		r.logged("ignoring the init of the command Claude Code is running")
		r.prompt("p2", "held h2")
		r.expect("agent_start", nil)
		r.open()
		r.quiet()
		r.logged("ignoring the success result of the command Claude Code is running")
		r.release("h2")
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p2", "agentInvoked": true})
	})
}

func TestADeliveryWithPicturesIsSentAsItsBlocks(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	inbox := r.dialInbox()
	inbox.deliverBlocks("ev1", "say what this is", []json.RawMessage{
		json.RawMessage(`{"type":"text","text":"say what this is"}`),
		json.RawMessage(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}`),
	})
	r.expect("agent_start", nil)
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want the delivery taken", answer)
	}
	r.expect("agent_end", nil)
	blocks := `"content":[{"type":"text","text":"say what this is"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]`
	if !strings.Contains(r.recorded(), blocks) {
		t.Errorf("Claude Code read %s, want the delivery's own blocks %s", r.recorded(), blocks)
	}
}

func TestTheBridgeEndsWithAnInboxClientConnected(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--resume", sessionID)
	r.prompt("p1", "say WAITING for CI")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	path := inboxPathOf(t, r)
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if answer, err := bufio.NewReader(conn).ReadBytes('\n'); err != nil || !strings.Contains(string(answer), "an id and content") {
		t.Fatalf("the inbox answered %q, %v", answer, err)
	}
	bound := Grace + drainTimeout + inboxFlushTimeout + flushTimeout
	clock.raise(bound)
	r.stopped()
	held := make(chan string, 1)
	watched := make(chan struct{})
	defer close(watched)
	go func() {
		seen, key := 0, ""
		for {
			select {
			case <-watched:
				return
			case <-time.After(testwait.Poll):
			}
			found, ok := heldOnTheWallClock(allStacks())
			switch {
			case !ok:
				seen, key = 0, ""
			case firstLine(found) != key:
				seen, key = 1, firstLine(found)
			default:
				seen++
			}
			if seen == heldSamples {
				held <- found
				return
			}
		}
	}()
	select {
	case code := <-r.done:
		r.done <- code
	case found := <-held:
		t.Errorf("the bridge told to stop with an inbox client connected waits on the wall clock, which no clock of its moves, so the shim's kill would come first; held in %d samples in a row:\n%s", heldSamples, found)
		select {
		case code := <-r.done:
			r.done <- code
		case <-time.After(waitBound(t)):
			t.Fatal("the bridge held on the wall clock did not end either before its testwait bound expired")
		}
	case <-time.After(waitBound(t)):
		t.Fatalf("the bridge told to stop with an inbox client connected did not end within its own bound of %s on its clock, nor before its testwait bound expired", bound)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the inbox's directory %s is still there (%v)", filepath.Dir(path), err)
	}
}

func TestAClaudeCodeThatStopsReadingEndsTheBridge(t *testing.T) {
	t.Parallel()
	controlRequest := `{"type":"control_request","request_id":"` + strings.Repeat("r", 1000) + `","request":{"subtype":"can_use_tool"}}`
	tmp := testtmp.Dir(t, InboxLongestPath)
	dir := t.TempDir()
	stream := filepath.Join(dir, "stream")
	if err := os.WriteFile(stream, []byte(strings.Repeat(controlRequest+"\n", 2*claudeQueueLength)), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, daemon := io.Pipe()
	t.Cleanup(func() { _ = daemon.Close() })
	logged := &lockedBuffer{}
	cfg := Config{Argv: []string{"/bin/sh", "-c", "cat " + shellprefix.Literal(stream) + "\nexec sleep 86400\n"}, Env: append(os.Environ(), "CLAUDE_CONFIG_DIR="+dir),
		SessionID: sessionID, Stdin: stdin, Stdout: io.Discard, Log: logged, TempDir: tmp}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	type ended struct {
		code int
		err  error
	}
	done := make(chan ended, 1)
	go func() {
		code, err := Run(ctx, cfg)
		done <- ended{code, err}
	}()
	select {
	case end := <-done:
		if end.err != nil {
			t.Errorf("Run: %v", end.err)
		}
		if end.code != 128+int(syscall.SIGTERM) {
			t.Errorf("exit status %d, want %d, Claude Code's once SIGTERM ended it:\n%s", end.code, 128+int(syscall.SIGTERM), logged)
		}
	case <-testwait.Context(t).Done():
		stop()
		if match := regexp.MustCompile(`\(pid (\d+)\)`).FindStringSubmatch(logged.String()); match != nil {
			pid, _ := strconv.Atoi(match[1])
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
		}
		t.Fatalf("the bridge did not end after Claude Code no longer read, before its testwait bound expired:\n%s", logged)
	}
	overflow := "Claude Code has left " + strconv.Itoa(claudeQueueLength) + " lines unread"
	if n := strings.Count(logged.String(), overflow); n != 1 {
		t.Errorf("the bridge said %q %d times, want once:\n%s", overflow, n, logged)
	}
	if !strings.Contains(logged.String(), "Claude Code stopped reading its input: sending SIGTERM to Claude Code") {
		t.Errorf("the bridge did not end Claude Code:\n%s", logged)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		if matched, _ := filepath.Match("legion-claude-*", entry.Name()); matched {
			left = append(left, filepath.Join(tmp, entry.Name()))
		}
	}
	if len(left) > 0 {
		t.Errorf("the bridge left %q in TMPDIR", left)
	}
}

//nolint:paralleltest // each row sets TMPDIR with t.Setenv.
func TestTheInboxOpensUnderATMPDIROfAnyLength(t *testing.T) {
	limit := testtmp.MaxSocketPath
	for _, row := range []struct {
		bytes       int
		opens       int
		underTMPDIR bool
	}{
		{bytes: limit - 36, opens: 1, underTMPDIR: true},
		{bytes: limit - 35, opens: 32},
		{bytes: limit - 26, opens: 1},
		{bytes: 200, opens: 1},
	} {
		t.Run(fmt.Sprintf("%d bytes", row.bytes), func(t *testing.T) {
			for _, explicit := range []bool{false, true} {
				name := "TMPDIR"
				if explicit {
					name = "explicit directory"
				}
				t.Run(name, func(t *testing.T) {
					tmp := tmpDirOfLength(t, row.bytes)
					tempDir := ""
					if explicit {
						tempDir = tmp
						t.Setenv("TMPDIR", testtmp.Dir(t, InboxLongestPath))
					} else {
						t.Setenv("TMPDIR", tmp)
					}
					for range row.opens {
						stop := make(chan struct{})
						in, err := listenInbox(tempDir, make(chan event), stop, wallClock{}, log.New(io.Discard, "", 0))
						if err != nil {
							t.Fatalf("under a temporary directory of %d bytes: %v", len(tmp), err)
						}
						dir := filepath.Dir(in.path)
						answer, answerErr := answerToALineWithNoID(in.path, waitBound(t))
						info, statErr := os.Stat(dir)
						close(stop)
						in.close()
						if answerErr != nil || !strings.Contains(answer, malformedDelivery) {
							t.Errorf("the inbox %s answered a line with no id %q, %v; want its refusal", in.path, answer, answerErr)
						}
						if statErr != nil {
							t.Errorf("the inbox's directory: %v", statErr)
						} else if perm := info.Mode().Perm(); perm != 0o700 {
							t.Errorf("the inbox's directory %s has mode %v, want 0700: this user's alone", dir, perm)
						}
						if row.underTMPDIR && filepath.Dir(dir) != tmp {
							t.Errorf("the inbox %s is not in the requested temporary directory %s, which has room for it", in.path, tmp)
						}
						if !row.underTMPDIR && filepath.Dir(dir) != "/tmp" {
							t.Errorf("the inbox %s is not under /tmp when the requested temporary directory %s leaves no room for it", in.path, tmp)
						}
						if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("the inbox's directory %s is still there after close (%v)", dir, err)
						}
					}
				})
			}
		})
	}
}

func tmpDirOfLength(t *testing.T, n int) string {
	t.Helper()
	base := testtmp.Dir(t, strings.Repeat("x", max(testtmp.MaxSocketPath+1-n, 0)))
	dir := filepath.Join(base, strings.Repeat("x", n-len(base)-1))
	if len(dir) != n {
		t.Fatalf("the directory %s is %d bytes, not %d: the test's TMPDIR is not in clean form", dir, len(dir), n)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func answerToALineWithNoID(path string, bound time.Duration) (string, error) {
	conn, err := net.Dial("unix", path)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(bound)); err != nil {
		return "", err
	}
	if _, err := conn.Write([]byte("{}\n")); err != nil {
		return "", err
	}
	return bufio.NewReader(conn).ReadString('\n')
}

type lockedBuffer = testlog.Buffer

const deadlineMargin = 30 * time.Second

func waitBound(t *testing.T) time.Duration {
	return testwait.Remaining(t)
}

func cleanupBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)
}

func gateWait(t *testing.T) time.Duration {
	return testwait.Bounded(t, 1<<60, deadlineMargin)
}

const rigWaitBound = 4 * max(unreadBound, initializeTimeout)

func rigWait(t *testing.T) time.Duration {
	return max(testwait.Bounded(t, rigWaitBound, deadlineMargin), 0)
}

func inboxPathOf(t *testing.T, r *rig) string {
	t.Helper()
	for _, line := range strings.Split(r.recorded(), "\n") {
		if path, ok := strings.CutPrefix(line, "inbox "); ok && path != "" {
			return path
		}
	}
	t.Fatalf("Claude Code was told no inbox: %s", r.recorded())
	return ""
}

func TestUnknownRequestsAreRefusedByName(t *testing.T) {
	t.Parallel()
	r := newRig(t, "-p", "--resume", sessionID)
	r.send(shimwire.Raw{Type: "steer", JSON: []byte(`{"type":"steer","id":"s1","message":"x"}`)})
	frame := r.expect("response", map[string]any{"id": "s1", "command": "steer", "success": false})
	if !strings.Contains(frame["error"].(string), "does not support steer") {
		t.Errorf("the refusal is %q", frame["error"])
	}
	if code, coded := frame["code"]; coded {
		t.Errorf("the refusal of a command the bridge does not support carries code %v, want none: it is no busy answer", code)
	}
}

func TestTheShimClosingInputEndsClaudeCode(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, &stopClock{}, "-p", "--resume", sessionID)
	r.prompt("p1", "say WAITING")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	_ = r.daemon.Close()
	select {
	case code := <-r.done:
		if code != 0 {
			t.Errorf("exit status %d, want Claude Code's 0", code)
		}
		r.done <- code
	case <-time.After(waitBound(t)):
		t.Fatal("the bridge outlived its input: it did not end before its testwait bound expired")
	}
}

func TestConfigure(t *testing.T) {
	base := []string{"LEGION_ROLE=tester", "LEGION_ISSUE=ACME-2"}
	cfg, err := Configure([]string{"claude", "-p", "--session-id=" + sessionID}, base)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Seed || cfg.SessionID != sessionID || cfg.Title != "Legion tester · ACME-2" || cfg.SaveGate {
		t.Errorf("Configure = %+v", cfg)
	}
	cfg, err = Configure([]string{"claude", "--resume", sessionID, "-p"}, []string{claudelaunch.SaveGateVariable + "=1"})
	if err != nil || cfg.Seed || cfg.SessionID != sessionID || !cfg.SaveGate {
		t.Errorf("resume in a pod whose disk dies with it: %+v, %v", cfg, err)
	}
	for _, tc := range []struct {
		argv []string
		env  []string
		want string
	}{
		{nil, base, "no claude command"},
		{[]string{"claude", "-p"}, base, "exactly one --session-id or --resume"},
		{[]string{"claude", "--session-id", "a", "--resume", "a"}, base, "exactly one"},
		{[]string{"claude", "--resume="}, base, "--resume names no session"},
		{[]string{"claude", "--session-id", "a"}, nil, "LEGION_ROLE and LEGION_ISSUE"},
	} {
		if _, err := Configure(tc.argv, tc.env); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Configure(%q) = %v, want %q", tc.argv, err, tc.want)
		}
	}
}
