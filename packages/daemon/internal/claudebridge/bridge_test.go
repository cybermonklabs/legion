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
	"net"
	"os"
	"os/exec"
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
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fakeClaudeEnv makes the test binary a stand-in for `claude -p` in stream-json: it records every
// line it reads to FAKE_CLAUDE_RECORD and answers each as fakeClaude's script says.
const fakeClaudeEnv = "LEGION_TEST_FAKE_CLAUDE"

// fakeClaudeGateEnv names the file whose appearance lets a replay write its stream's last line
// (rig.open), so a test can act while the turn that line ends is still running.
const fakeClaudeGateEnv = "FAKE_CLAUDE_GATE"

// fakeClaudeGateDeadlineEnv names, in RFC 3339 with nanoseconds, the moment a replay stops waiting
// for the gate: the test binary's deadline less deadlineMargin (gateWait), which no wait of the
// rig outlasts.
const fakeClaudeGateDeadlineEnv = "FAKE_CLAUDE_GATE_DEADLINE"

// stopClock is a Config.Clock for a row that reads the bridge's stop against the bounds the bridge
// states (Run, end), not against the time a loaded machine takes. Until the row raises it, no timer
// on it fires, so no bound of the bridge's ends a wait of the stand-in's, however slow the machine
// makes the stand-in. Once raised to ceiling, a timer fires the moment its deadline, the clock's
// time when it was asked for plus its length, is within ceiling, and never otherwise: each bound the
// bridge takes runs its full length from the time it was asked for, as on a real clock, so timers
// that run at the same time end by the later deadline, and a hold of the bridge's on this clock that
// would pass the ceiling never ends. The bridge has no wall-clock wait of its own to race the clock
// (TestTheBridgeWaitsOnlyOnItsClock).
type stopClock struct {
	mu      sync.Mutex
	raised  bool
	now     time.Duration // the clock's time since it started
	ceiling time.Duration
	waiting []stopTimer
}

// stopTimer is a timer of a stopClock that has not fired: its length, its deadline and the channel
// it fires on.
type stopTimer struct {
	length, deadline time.Duration
	fires            chan time.Time
}

// Now is the clock's start plus how far it has been raised.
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

// raise lets the bridge's bounds run up to ceiling on the clock, firing each waiting timer whose
// deadline is within it, in deadline order. The caller holds no lock.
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

// fire fires timer, moving the clock on to its deadline where that is later, when the clock is
// raised and the deadline is within the ceiling. The caller holds c.mu.
func (c *stopClock) fire(timer stopTimer) bool {
	if !c.raised || timer.deadline > c.ceiling {
		return false
	}
	c.now = max(c.now, timer.deadline)
	timer.fires <- time.Unix(0, 0).Add(c.now)
	return true
}

// TestMain runs this binary as the fake Claude Code where fakeClaudeEnv is set, and runs the tests
// otherwise. Only TestMain makes the fake of a copy a test starts: in a build of these tests
// without it, such a copy runs the tests, each of which starts copies that run them again.
// fakeClaudeCopy refuses to start a copy in such a process (fakeClaudeCopyRefusal), and
// TestACopyStartedAsTheFakeClaudeRunsAsTheFake fails in such a build by name.
func TestMain(m *testing.M) {
	if os.Getenv(fakeClaudeEnv) == "1" {
		os.Exit(fakeClaude())
	}
	// A copy that runs a test as Claude Code (e6Run) gets the capture's --settings before the "--"
	// that ends the testing package's flags, which the testing package does not know.
	if i := slices.Index(os.Args, "--settings"); os.Getenv(fakeClaudeEnv) == "0" && i > 0 && i+1 < len(os.Args) {
		os.Args = slices.Delete(os.Args, i, i+2)
	}
	var err error
	if packageTestdata, err = filepath.Abs("testdata"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(testwait.Run(m))
}

// packageTestdata is the package's testdata directory, absolute, read before any test changes
// its working directory (t.Chdir); every fake the rig starts reads its fixtures there.
var packageTestdata string

// fakeClaudeCopy is the path of this test binary, which a test runs as the fake Claude Code with
// fakeClaudeEnv=1 in the copy's environment. It fails t where fakeClaudeCopyRefusal refuses.
func fakeClaudeCopy(t *testing.T) string {
	t.Helper()
	if err := fakeClaudeCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

// fakeClaudeCopyRefusal is why this process may start no copy of this test binary, nil when it
// may. A process that has fakeClaudeEnv=1 was started as the fake Claude Code, and TestMain runs
// such a process as the fake, so one that runs the tests runs in a build without TestMain, and a
// copy started there would run the tests again.
func fakeClaudeCopyRefusal() error {
	if os.Getenv(fakeClaudeEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a test started it as the fake Claude Code, but it runs the tests: this build of the tests has no TestMain that runs the fake, and a copy started here would run the tests again", fakeClaudeEnv)
	}
	return nil
}

// fakeClaudeCopyRefusal, which fakeClaudeCopy asks before any copy starts, refuses a process that
// has fakeClaudeEnv=1 and no other. While TestMain is in the build no copy reaches it, so this test
// is what holds the refusal.
func TestAProcessStartedAsTheFakeClaudeStartsNoCopy(t *testing.T) {
	fixtureenv.Unset(t, fakeClaudeEnv)
	if err := fakeClaudeCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", fakeClaudeEnv, err)
	}
	t.Setenv(fakeClaudeEnv, "1")
	if err := fakeClaudeCopyRefusal(); err == nil || !strings.Contains(err.Error(), fakeClaudeEnv+"=1") {
		t.Fatalf("with %s=1: %v, want a refusal that names it", fakeClaudeEnv, err)
	}
}

// A copy started with fakeClaudeEnv=1 runs as the fake Claude Code: it records its arguments, -h
// among them. In a build without TestMain, the testing package reads -h before any test runs,
// prints its own flag usage and exits, so the copy records nothing, this test fails there by name,
// and the copy starts no copy of its own.
func TestACopyStartedAsTheFakeClaudeRunsAsTheFake(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "record")
	cmd := exec.CommandContext(testwait.Context(t), fakeClaudeCopy(t), "-h")
	cmd.Env = append(os.Environ(), fakeClaudeEnv+"=1", "FAKE_CLAUDE_RECORD="+record)
	out, err := cmd.CombinedOutput()
	recorded, readErr := os.ReadFile(record)
	if want := "argv -h\n"; err != nil || readErr != nil || !strings.HasPrefix(string(recorded), want) {
		t.Fatalf("a copy started as the fake Claude Code with -h: %v, recorded %q (%v), want exit 0 and a record that starts %q\n%s", err, recorded, readErr, want, out)
	}
}

// fakeClaude answers Claude Code's stream-json the way the probes recorded it: each user message
// gets a system/init, then, once the step takes it, its user row in the transcript and the message
// re-emitted as --replay-user-messages does (the same message, marked isReplay), then its script's
// lines, then a result. A user line whose uuid the fake already read in this process runs nothing:
// it gets its re-emission alone, as Claude Code 2.1.310 and 2.1.311 skip a stdin line whose uuid
// they already read ("Skipping duplicate user message").
// A user message's text picks its script:
//   - "/rename <title>": no init and no re-emission, an assistant line naming the title, a success
//     result;
//   - "handoff ok": a `legion` handoff_complete call and its result;
//   - "say <text>": an assistant message of text;
//   - "models <model>…": an assistant message of text for each model named, each naming its own
//     model, as Claude Code names the model that wrote each message;
//   - "held <name>": the re-emission only once the test releases name (rig.release);
//   - "wait <name>": an assistant message "done" only once the test releases name;
//   - "die": exits, never re-emitting it;
//   - "fail <text>": an assistant message of text, then an error_during_execution result, as a
//     turn a tool failed in ends, which is no provider failure;
//   - "api-error-529 <text>": the same text, then the result a provider failure ends a turn with
//     — `terminal_reason` "api_error" and `api_error_status` 529 — as the recordings carry it
//     (testdata/api-error-529.jsonl:5);
//   - "refusal <text>": the result a content filter's refusal ends a turn with, which is the
//     same but names no `api_error_status` (testdata/refusal-turn.jsonl:5);
//   - "max-turns": a result Claude Code's own turn limit ended, which is no provider failure;
//   - "maxturns <text>": an assistant message of text, then an error_max_turns result, which is
//     Claude Code's own cap on the steps of one turn rather than the provider failing it;
//   - "fail-when <name>": a step the provider failed, held until the test opens the gate <name>,
//     so a test can decide what has reached the bridge before the failure does;
//   - "replay <file>": no init of the fake's own — the lines of testdata/<file>, a recorded Claude
//     Code stream, written as they were recorded, the last held back until the gate opens;
//   - "stoppable <file>": replays a recorded interrupt, waiting for the control requests at the
//     recorded boundaries and for the test's "stop-result" release before the result. Words after
//     the file leave the recorded re-emission without the message, so it re-emits no delivery, and
//     where they hold "<local-command-stdout>" or "<bash-stdout>" the message is appended to the
//     transcript first (appendTranscriptRow);
//   - in either, a recorded re-emission of the input comes after a started row of that input,
//     which the fake writes where none came since it read the input: Claude Code 2.1.310 and
//     2.1.311 write it before the echo of each line they run (echoTakes);
//   - "foreign-result-<queued|started>-<named|unnamed>": the input queued (and started), then,
//     after the bridge's interrupt and the test's "foreign-result" release, a result of another
//     turn, naming another input or none; after the "own-result" release, the input's own start,
//     init, re-emission and result;
//   - "background-first <success|failure|aborted> <queued|started|runs|runs-529|exit> <final state> [stop [late]]":
//     the input queued, a background turn's init (and, with stop, the bridge's interrupt answered),
//     and after the test's "background" release that turn's result: clean, a provider's 529, or
//     interrupted. With late, the input's queued row comes only after the stop's interrupt is
//     answered, so the bridge presses the stop before it reads any state of the input. After the
//     "own" release, the input's own rows: its final state alone, its start and final state, a
//     clean or 529-failing turn of its own, or an immediate exit;
//   - a message that holds "<local-command-stdout>" or "<bash-stdout>": no re-emission, and the
//     message appended as a user row of its input's uuid to the session's transcript
//     (appendTranscriptRow) before the result, as Claude Code 2.1.310 writes and answers such a
//     message but echoes none of it; then an assistant message "done";
//   - "dropped <text>": neither the re-emission nor a transcript row, as a message Claude Code
//     ends its step without taking; then an assistant message "done";
//   - anything else: an assistant message "done".
func fakeClaude() int {
	// The test binary's main under Bazel (rules_go's RegisterTimeoutHandler, which every process of
	// it runs once TEST_TIMEOUT is set, a copy started here included) catches SIGTERM and does
	// nothing with it; the fake, like Claude Code, ends on it.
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
	// inputPending is a user line read whose result the fake has not written yet; inputStarted is a
	// started row of it written since it was read.
	var inputPending, inputStarted bool
	emit := func(v any) {
		if row, ok := v.(map[string]any); ok && row["type"] == "command_lifecycle" && row["state"] == "started" && row["command_uuid"] == inputUUID {
			inputStarted = true
		}
		_ = out.Encode(v)
	}
	// released waits for the test to create name beside the record, and takes it.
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
	// named names the input a fake result answers, as Claude Code 2.1.310 does for an input with
	// a uuid (e6Recorded[40]). The seed carries none, so its result names none.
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
	// failed is the result of a step Claude Code could not finish on a tool or on itself, which
	// is no failure of the provider's: it names no terminal_reason.
	failed := func() {
		emit(named(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true,
			"errors": []string{"API Error: 529 overloaded"}}))
	}
	// providerFailed is the result a provider failure ends a turn with, as the recordings carry
	// it: subtype "success" with is_error true and terminal_reason "api_error"
	// (testdata/api-error-529.jsonl:5). status is the api_error_status it names, and zero is the
	// refusal, which names none (testdata/refusal-turn.jsonl:5).
	providerFailed := func(status int) {
		line := named(map[string]any{"type": "result", "subtype": "success", "is_error": true,
			"terminal_reason": "api_error", "errors": []string{"API Error: 529 overloaded"}})
		if status != 0 {
			line["api_error_status"] = status
		}
		emit(line)
	}
	// With FAKE_CLAUDE_READ_AHEAD set, a reader records each line the bridge writes as soon as it
	// is written, one line ahead of the script, so a test reads what the bridge handed over while
	// the script still holds its turn.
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
	// seen is each user line's uuid the fake read: Claude Code keeps the uuids of the stdin lines
	// it reads for the process's life, whatever became of each line, and checks each later line
	// against them before it queues it.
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
			// A replay with no message is the recorded line a stoppable script plays unechoed
			// (playStopFixture): it is no echo of the input.
			if frame["isReplay"] == true && frame["message"] != nil {
				frame["uuid"], changed = inputUUID, true
				// Claude Code writes the started row of each line it runs before that line's echo
				// (echoTakes), and a recording cut to the turn's own lines holds none of it.
				if !inputStarted && inputUUID != "" && os.Getenv("FAKE_CLAUDE_NO_LIFECYCLE") == "" {
					emit(map[string]any{"type": "command_lifecycle", "command_uuid": inputUUID, "state": "started"})
				}
			}
			if frame["type"] == "result" || frame["type"] == "system" && frame["subtype"] == "init" {
				named(frame)
				changed = changed || inputUUID != ""
			}
		}
		// A line that names no input goes out as recorded, byte for byte: a test that keeps what
		// Claude Code wrote compares those bytes.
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
					// The refusal proves the bridge has read command_lifecycle before a test acts.
					emit(map[string]any{"type": "control_request", "request_id": "command-open"})
					if reply, err := read(); err != nil || reply.Response.Subtype != "error" || reply.Response.RequestID != "command-open" {
						return 3
					}
					if command == "idle" {
						released("command-idle")
						for _, line := range lines[2:] { // no interrupt response in the idle case
							write(line)
						}
					}
				}
				if file := os.Getenv("FAKE_CLAUDE_SELF_STARTED"); file == "ends-by-itself" {
					// A turn of Claude Code's own whose result comes before the interrupt takes
					// it: the interrupt is answered as an idle one is, and the turn ends as it
					// would have without it.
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
				// Claude Code's answer to a cancel of an input it holds in no queue: the fake reads
				// one between turns only for a frame its script already took or ran.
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
		// claude-envoy 7.3.0's card carries the Send's text after its envelope (releasedCard); a
		// card whose text is a cancel script plays it, as that Send's own line would.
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
		// Claude Code 2.1.310 wraps a UUID-bearing user input in a command lifecycle too. With
		// FAKE_CLAUDE_NO_LIFECYCLE set the fake reports none, as a Claude Code that emits no states
		// does, whose frames the evidence rule leaves to the transcript's reads (evidence.go).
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
			// Neither written nor echoed.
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
			// The result reaches the pipe in two writes, as a line Claude Code writes into a pipe
			// the bridge has stopped reading does: its first half, and the rest with its newline
			// once the test releases result-end.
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
			// The main conversation's model calls a subagent, which answers on a model of its
			// own: Claude Code writes the subagent's messages as assistant lines that name the
			// tool call they serve in parent_tool_use_id ("Follow subagent messages").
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
			// Claude Code's own end of a turn it ran out of turns in. This line is written here
			// rather than taken from a recording: no result of the Claude Code 2.1.310 refusal
			// measurement carries this subtype. It names the one terminal_reason that was measured,
			// which would put an error in the prompt_result were the subtype not excluded by name
			// (bridge.go's providerFailed).
			emit(map[string]any{"type": "result", "subtype": "error_max_turns", "is_error": true,
				"terminal_reason": "api_error", "errors": []string{"Reached max turns (30)"}})
			continue
		case strings.HasPrefix(body, "maxturns "):
			assistant(text(strings.TrimPrefix(body, "maxturns ")))
			emit(map[string]any{"type": "result", "subtype": "error_max_turns", "is_error": true,
				"errors": []string{"reached the maximum number of turns"}})
			continue
		case strings.HasPrefix(body, "fail-when "):
			// The step fails on the provider only once the test opens the gate. The fake cannot
			// order a delivery against its own result: both reach the bridge through two cases of
			// one select, and a queued delivery emits no frame for this process to see. So the
			// test sends the delivery, waits for the bridge's own log line saying it is queued,
			// and opens the gate; the failure then lands with the delivery already in the queue,
			// which is the order the case under test is about.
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

// fakeTranscript is the session's native transcript under the rig's CLAUDE_CONFIG_DIR, in the
// project directory holdTranscript holds it in too: where Claude Code appends a user row of each
// user message it takes.
func fakeTranscript() string {
	return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "project", sessionID+".jsonl")
}

// recordTranscriptAtStart records each row of fakeTranscript as the fake starts, the rows a resume
// of Claude Code reads, as "transcript-at-start <uuid> <parentUuid> <the row a Legion label names>",
// "-" for none. A transcript that is no regular file, as one a test holds as a pipe, records none.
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

// appendTranscriptRow appends message to fakeTranscript as the user row of uuid, in the layout
// Claude Code writes and nativeWrites reads, as one write of one whole line.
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

// appendTakenRow appends the user row of uuid as Claude Code does when it takes an input, unless a
// test holds the transcript (holdTranscript): then only the rows that test writes reach its pipe.
// A transcript a test made unwritable fails the append, which Claude Code does not report either.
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

// readPastCancels reads the fake's next input, first answering each cancel_async_message a stop
// writes before its interrupt cancelled false, as Claude Code answers one of an input a turn has
// taken: the fake's script runs the input on.
func readPastCancels(read func() (fakeClaudeInput, error), emit func(any)) (fakeClaudeInput, error) {
	input, err := read()
	for err == nil && input.Type == "control_request" && input.Request.Subtype == "cancel_async_message" {
		emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success",
			"request_id": input.RequestID, "response": map[string]any{"cancelled": false}}})
		input, err = read()
	}
	return input, err
}

// fakeClaudeTestdataEnv names the package's testdata directory, absolute, for a fake whose test
// changed its working directory (t.Chdir), so the fake's fixtures are found wherever it runs.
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

// playStopFixture keeps the recorded output order, replacing only the request id and the echo of
// the current test input. Each response waits for an interrupt; interrupt-before-prompt-check.jsonl
// and resume-initialize.jsonl put the last response after the result, so the result waits for that
// interrupt too. The result gate lets a test act after the control response but before the bridge
// can conclude that the stop took.
func playStopFixture(record *os.File, file string, message json.RawMessage, read func() (fakeClaudeInput, error),
	write func([]byte), release func(string), burst func()) bool {
	lines := stopFixture(file)
	if file == "resume-initialize.jsonl" {
		lines = lines[1:] // initialize was answered before this user line
	}
	if os.Getenv("FAKE_CLAUDE_OPEN_COMMAND") != "" {
		command := stopFixture("interrupt-command.jsonl")
		lines = append(command[1:], lines[1:]...) // the command's answer is the first interrupt's
	}
	isControl := func(line []byte) bool { return bytes.Contains(line, []byte(`"type":"control_response"`)) }
	// A stop cancels a frame Claude Code has reported no state of before its interrupt; the
	// recordings run the frame's turn, and Claude Code answers a cancel of such a frame false.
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
				// The command's init and result have arrived, but not the step's
				// init. Any early retry would arrive before this refusal.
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

// replay writes a recorded Claude Code stream line for line, holding its last line back until the
// gate opens. The recordings are of Claude Code 2.1.310 in print mode: each of their lines is what
// that binary wrote, never written by hand. background-turn.jsonl and background-during-prompt.jsonl
// were recorded against the provider; refusal-turn.jsonl, api-error-529.jsonl and
// api-error-429.jsonl against a stand-in endpoint that answered one refusal, one 529 and one 429
// in the Claude Code 2.1.310 refusal measurement. They are its out-refusal.jsonl, out-e529.jsonl
// and out-e429.jsonl. A stream is one recording trimmed to the lines a case needs, and
// commandBlockInTurn is the only one whose lines stand in another order than the recorded one,
// which its own comment says. command-init-first.jsonl is made by hand, not recorded.
// subagent-turn.jsonl is the one recording of another release, Claude Code 2.1.311, the version
// both pins name. It is the whole stream of one session against a stand-in endpoint.
// TestASubagentLineEndsNoResponse says what that endpoint served.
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

// waitForGate waits for the test to open the gate, and answers at once when none is set. Its one
// bound is the moment fakeClaudeGateDeadlineEnv names, which no wait of the rig outlasts
// (gateWait): a test a loaded machine makes slow to open the gate still opens it first, and one
// that never does fails by name at its own wait, the held line never written, rather than reading
// a line the gate let through on its own.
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

// rig runs one bridge over the fake Claude: frames go in through daemon, come out on frames.
type rig struct {
	t       *testing.T
	daemon  *io.PipeWriter
	frames  chan map[string]any
	record  string
	log     *lockedBuffer
	gate    string
	done    chan int
	stopped context.CancelFunc
	// read is closed once the bridge's output is read to its end. closing, closed by the rig's
	// cleanup, has that read drop the frames no test takes any more, so it ends however many are
	// left unread.
	read, closing chan struct{}
	// failures is what the rig's goroutines found wrong, for the rig's cleanup to report on the
	// test's goroutine: a goroutine that calls t once its test has returned panics the test binary.
	mu       sync.Mutex
	failures []string
}

// newRig runs one bridge over the fake Claude Code, with the environment a pane gives it, less the
// variables that name a daemon (rigEnviron).
func newRig(t *testing.T, args ...string) *rig {
	t.Helper()
	return newRigWithEnv(t, nil, args...)
}

// newRigWithEnv is newRig with more of the pane's environment than a bare bridge needs: the
// daemon, boot token file and generation a bridge reports its turns with (turnoutcome.go).
func newRigWithEnv(t *testing.T, extra []string, args ...string) *rig {
	t.Helper()
	return startRig(t, extra, nil, args...)
}

// newRigOn is newRig with the bridge's timers on clock (Config.Clock).
func newRigOn(t *testing.T, clock Clock, args ...string) *rig {
	t.Helper()
	return startRig(t, nil, clock, args...)
}

// startRig runs one bridge over the fake Claude Code with extra on top of the pane's environment
// less the variables that name a daemon (rigEnviron), its timers on clock, or on the wall clock
// where clock is nil.
func startRig(t *testing.T, extra []string, clock Clock, args ...string) *rig {
	t.Helper()
	return startRigWith(t, extra, clock, nil, args...)
}

// startRigWith is startRig with configure, where set, changing the bridge's Config before Run
// starts: the journal's store and file seams, among them.
func startRigWith(t *testing.T, extra []string, clock Clock, configure func(*Config), args ...string) *rig {
	t.Helper()
	dir := t.TempDir()
	// Run opens the inbox under the process TMPDIR, so the rig places that directory itself, with
	// room for the inbox's socket.
	t.Setenv("TMPDIR", testtmp.Dir(t, InboxLongestPath))
	record, gate := filepath.Join(dir, "record"), filepath.Join(dir, "gate")
	argv := append([]string{fakeClaudeCopy(t)}, args...)
	env := append(rigEnviron(), fakeClaudeEnv+"=1", "FAKE_CLAUDE_RECORD="+record, fakeClaudeGateEnv+"="+gate, fakeClaudeTestdataEnv+"="+packageTestdata,
		fakeClaudeGateDeadlineEnv+"="+time.Now().Add(gateWait(t)).Format(time.RFC3339Nano),
		"CLAUDE_CONFIG_DIR="+dir, "LEGION_ROLE=implementer", "LEGION_ISSUE=ACME-7")
	// A provider switch the pod sets would keep the capture from starting (captureBypass); a
	// test that wants one names it in extra.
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
	if configure != nil {
		configure(&cfg)
	}
	r := &rig{t: t, daemon: inW, frames: make(chan map[string]any, 100), record: record, gate: gate,
		log: logged, done: make(chan int, 1), read: make(chan struct{}), closing: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r.stopped = cancel
	go func() {
		defer close(r.read)
		// However this read ends, the rest of the output is drained, so no write of the bridge's
		// waits on a reader that stopped.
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

// failed keeps a failure one of the rig's goroutines found, which the rig's cleanup reports.
func (r *rig) failed(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

// rigEnviron is the test process's environment without the variables that name a daemon to report
// turns to: in a Legion pod they name the live daemon and the role's boot token, and a test must
// never post a turn there. A rig that reports passes its own (newReportingRig).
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

// nextRaw is the next frame the bridge wrote, pane summaries (tool_execution_start) included,
// waited for for rigWait.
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

// nextWithSummaries is the next frame the bridge wrote that names no model (namesAModel), pane
// summaries (tool_execution_start) included.
func (r *rig) nextWithSummaries() map[string]any {
	r.t.Helper()
	for {
		if frame := r.nextRaw(); !namesAModel(frame) {
			return frame
		}
	}
}

// next is nextWithSummaries without the pane summaries: the cases that read next are about turns.
func (r *rig) next() map[string]any {
	r.t.Helper()
	for {
		if frame := r.nextWithSummaries(); frame["type"] != "tool_execution_start" {
			return frame
		}
	}
}

// answerFrame is whether frame is the message_end the bridge writes for each answer of a model,
// naming that model; the message_end of a failed turn names none.
func answerFrame(frame map[string]any) bool {
	message, _ := frame["message"].(map[string]any)
	_, named := message["model"]
	return frame["type"] == "message_end" && named
}

// namesAModel is whether frame only names a model, which says nothing about a turn. It is the name
// of a model that answered (answerFrame), or the launch's set model, which the bridge names once.
func namesAModel(frame map[string]any) bool {
	return answerFrame(frame) || frame["type"] == "legion_set_model"
}

// expect is the next frame, which must be a typ frame carrying every field of want.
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

// quiet holds that the bridge writes no frame within a short while, but a frame that only names a
// model (namesAModel).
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

// open lets a replay write the last line of its recorded stream (fakeClaudeGateEnv).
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

// waitFor waits for holds for rigWait, failing with what it waited for.
func (r *rig) waitFor(what string, holds func() bool) {
	r.t.Helper()
	wait := rigWait(r.t)
	if !testwait.Holds(wait, 5*time.Millisecond, holds) {
		r.t.Fatalf("waited %s for %s; the bridge logged:\n%s\nClaude Code recorded:\n%s", wait, what, r.log, r.recorded())
	}
}

// logged waits for the bridge to log text.
func (r *rig) logged(text string) {
	r.t.Helper()
	r.waitFor("the log line "+strconv.Quote(text), func() bool { return strings.Contains(r.log.String(), text) })
}

// queued waits until the delivery id waits for the next step and can be that step. The bridge
// hands a line over under a native UUID, the one it derives for a line that names none included,
// only once a read of the native transcript has loaded a snapshot (sendable), and the first read
// starts when such a delivery arrives. A step that ends before then ends its turn, and the
// delivery runs as a turn of its own once the read lands, so a test that orders a step's end after
// a delivery queued mid-turn waits for both (TestASendQueuedBeforeTheFirstReadLoadsRunsOnceAsATurnOfItsOwn
// pins the other order).
func (r *rig) queued(id string) {
	r.t.Helper()
	r.logged("Envoy delivery " + id + " waits for the next step")
	r.logged("bytes of the native transcript in")
}

// release lets the fake's "held <name>" or "wait <name>" go on, once it has taken the release.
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

// inboxClient is one connection to the bridge's inbox, which claude-envoy's channel server keeps
// for every delivery, writing each without waiting for the answers before it.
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

// deliverBlocks is one delivery that carries Claude Code's own content blocks beside its text, as
// claude-envoy writes a person's own message and the pictures it embeds (src/legion-inbox.ts).
func (c *inboxClient) deliverBlocks(id, content string, blocks []json.RawMessage) {
	c.t.Helper()
	c.writeLine(InboxDelivery{ID: id, Content: content, Blocks: blocks})
}

// answer is the inbox's next answer, waited for for rigWait.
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

// noAnswer holds that the inbox answers nothing within a short while.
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
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", "say WAITING for CI")
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	if strings.Contains(r.recorded(), "/rename") {
		t.Fatalf("a resumed session was seeded: %s", r.recorded())
	}
}

func TestATurnIsOneUserMessageWhenTheHandoffSucceeds(t *testing.T) {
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

// A prompt during a turn is acknowledged and then refused busy: the bridge's words (busyWords) and
// beside them the busy code (shimwire.CodeSessionBusy), which the daemon's stream mints as the
// agent being in a turn of its own (outcome_test.go), so the daemon takes the task back uncharged
// and sends it again at the turn's end. The gate holds the turn's own result back, so the turn is
// still running when the second prompt arrives.
func TestAPromptDuringATurnIsRefusedBusy(t *testing.T) {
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

// A step Claude Code ends in error reaches the daemon as Oh My Pi reports a failed step: the
// assistant message_end with stopReason "error" and the failure as its errorMessage.
func TestAFailedStepIsOhMyPisFailedMessage(t *testing.T) {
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

// The prompt_result of a turn the provider failed carries the failure, as Oh My Pi's does
// (shimwire.PromptError). The daemon classifies that error, sends the retained task to the same
// session again if it can clear, and fails the claim if it cannot. A turn Claude Code's own
// limit ended, or one a tool failed in, is work the agent did, not a provider-error turn, so its
// prompt_result carries no error. The message is Claude Code's own words, and the status is
// there only when Claude Code named one.
func TestOnlyAProviderFailureFillsThePromptResultsError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
		// errored is whether the frame carries an error object, and status the status in it.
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
			// False for every failure of the bridge's: it knows nothing that says one can clear,
			// and the daemon decides from the status alone (supervise's classifyProviderError).
			if failure["retryable"] != false {
				t.Errorf("retryable = %v, want false", failure["retryable"])
			}
			if failure["httpStatus"] != tc.status {
				t.Errorf("httpStatus = %v, want %v", failure["httpStatus"], tc.status)
			}
		})
	}
}

// An Envoy delivery during a turn is the turn's next user message; one between turns starts a turn.
// Either way the inbox answers it once Claude Code has taken it, and refuses a malformed one.
func TestEnvoyDeliveriesBecomeUserTurns(t *testing.T) {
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
	// The prompt's turn is over and the bridge says so: the frame that names the prompt, which an
	// agent_end never does (shimwire.PromptResult).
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

// The inbox answers a delivery once Claude Code has taken it, re-emitting it as the user message it
// reads (--replay-user-messages), not once the bridge has queued or written it: a Claude Code that
// has read the delivery and not yet taken it holds the answer back.
func TestTheInboxAnswersOnceClaudeCodeTakesTheDelivery(t *testing.T) {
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

// Deliveries that arrive during a turn, written down one connection without waiting, are the turn's
// next steps in the order they came, and each is answered as Claude Code takes it, not before.
func TestDeliveriesQueuedInATurnAreAnsweredAsEachIsTaken(t *testing.T) {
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

// A delivery Claude Code never takes, because it exits first, is answered with an error: the one it
// read and exited without taking, and the one the bridge still held for the step after it.
func TestADeliveryClaudeCodeNeverTakesIsAnsweredWithAnError(t *testing.T) {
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

// The bridge's own user messages come back re-emitted too, and answer no delivery: the echo of the
// daemon's prompt leaves a delivery queued with the very same text unanswered until Claude Code
// takes that delivery in its turn.
func TestAPromptsEchoAnswersNoDelivery(t *testing.T) {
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

// backgroundTurn and backgroundDuringPrompt are the two recorded streams these cases drive the
// bridge with (replay). In backgroundTurn one prompt starts a background Bash command and ends its
// turn; the task finishes between turns, and lines 13-15 — task_updated, task_notification and
// background_tasks_changed, each naming the task and its run — are followed by the system/init of
// the turn Claude Code starts by itself, its assistant lines and its own result. In
// backgroundDuringPrompt the task finishes while a foreground command of the same turn still runs,
// and the same three lines arrive inside that turn, which has one result, its last line.
const (
	backgroundTurn         = "replay background-turn.jsonl"
	backgroundDuringPrompt = "replay background-during-prompt.jsonl"
)

// A background task that finishes between turns wakes Claude Code into a turn of its own, which
// the daemon is told of as a turn: agent_start when the init of that turn arrives, agent_end when
// its result does, and in between only what Claude Code's own lines carry. The prompt's turn ends
// on its own result first, so the daemon sees two turns, not one long one — and only the first
// carries a prompt_result behind it, which is the whole of how the daemon tells them apart.
func TestATurnClaudeCodeStartsByItselfIsATurnOfTheDaemons(t *testing.T) {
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
	// The prompt's turn carries one tool call, the background Bash command, which the bridge shows
	// on the pane; the turn Claude Code started by itself calls no tool, so the bridge writes
	// nothing of its own between that turn's start and its end but the names of the model that
	// answered in it, which TestTheBridgeNamesClaudesModel reads.
	want := []string{"agent_start", "tool_execution_start", "agent_end", "prompt_result", "agent_start", "agent_end"}
	if !slices.Equal(types, want) {
		t.Fatalf("the daemon saw %q, want %q", types, want)
	}
	r.quiet()
}

// Each answer of Claude Code's model reaches the daemon as Oh My Pi's message_end names one: the
// model under message.model, the provider anthropic. That is what the record of a step names as
// the model that served it, so each message names the model that wrote it: two models answering
// in one turn are named in their order, neither as the model of the recording nor as the one before.
// A message no model wrote — Claude Code's `<synthetic>` answer to a provider's 429 — names no model.
func TestTheBridgeNamesClaudesModel(t *testing.T) {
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

	// A subagent answers on a model of its own, and its messages are no answer of the worker's: a
	// turn whose main model calls one names the main model alone.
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

// The three lines a background task writes when it finishes during a turn end no turn: the daemon
// sees one agent_start, and the agent_end only once the turn's own result arrives.
func TestABackgroundTaskFinishingDuringATurnDoesNotEndIt(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundDuringPrompt)
	r.expect("agent_start", nil)
	// The turn's two tool calls, the background command and the foreground one; the task's three
	// lines come between the second call and the turn's result, which the gate holds back.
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

// A prompt that arrives during a turn Claude Code started by itself is refused as one during any
// turn is, and the daemon sends it again at that turn's end; the turn itself is untouched, and
// Claude Code never reads the refused task.
func TestAPromptDuringAClaudeStartedTurnIsRefusedBusy(t *testing.T) {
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

// An Envoy delivery that arrives during a turn Claude Code started by itself is queued as it is
// during any turn — the turn runs on, and the inbox waits — and is the user message of the turn
// the bridge starts as soon as that one ends, answered once Claude Code takes it there.
func TestAnEnvoyDeliveryDuringAClaudeStartedTurnFollowsIt(t *testing.T) {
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

// commandBlock and the three streams beside it are the four the command cases drive the bridge
// with (replay), all four trimmed from one recorded run of the pinned Claude Code: a mod of the
// plugin's called `$.command.run({command:"context"})` nine seconds into a print-mode turn that
// was running `sleep 20`; the command waited for the turn, and its whole block — a
// `command_lifecycle` `started` row, a `system` `init`, the command's own output and a `result`
// of its own, then the `completed` row of the same command_uuid — landed after the turn's own
// result. commandBlock is the recorded order, the block between turns. commandBlockInTurn is the
// same recorded lines with the turn's own result moved last, so the block nests inside the turn
// it was called from, which is the shape the measurement did not produce and the bridge must
// read all the same. The two torn streams drop one lifecycle row each, as a real process's
// output can: commandBlockUnstarted a `completed` whose command never started, and
// commandBlockUnfinished a `started` whose `completed` never came.
const (
	commandBlock           = "replay command-block.jsonl"
	commandBlockInTurn     = "replay command-block-in-turn.jsonl"
	commandBlockUnstarted  = "replay command-block-unstarted.jsonl"
	commandBlockUnfinished = "replay command-block-unfinished.jsonl"
)

// A command's block between turns is no turn of anyone's: the daemon is told of no agent_start,
// no agent_end and no prompt_result for it. The command's `init` is not a turn Claude Code
// started by itself, and its `result` ends nothing, so the prompt's turn is the one turn the
// daemon sees.
func TestACommandsBlockBetweenTurnsIsNoTurn(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", commandBlock)
	r.expect("agent_start", nil)
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	// The block's `started`, its `init`, the command's output and its `result`; the `completed`
	// row is the stream's last line, which the gate holds back.
	r.quiet()
	r.open()
	r.quiet()
	// The block did arrive: what the bridge passed over is what it read.
	r.logged("ignoring the init of the command Claude Code is running")
	r.logged("ignoring the success result of the command Claude Code is running")
}

// A command's block inside a turn ends no step of that turn: the delivery that waits for the next
// step is neither sent during the block nor answered errNotTaken by the command's result, and the
// turn's own result, which comes after the block, ends the step as it always did — the delivery
// is sent then, taken, and the turn ends with its prompt_result behind it.
func TestACommandsBlockInsideATurnEndsNoStep(t *testing.T) {
	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", commandBlockInTurn)
	r.expect("agent_start", nil)
	inbox := r.dialInbox()
	inbox.deliver("ev1", "say the CI is green")
	r.logged("Envoy delivery ev1 waits for the next step")
	inbox.noAnswer()
	r.quiet()
	// The turn's own result, the stream's last line.
	r.open()
	if answer := inbox.answer(); answer != (InboxAnswer{ID: "ev1", OK: true}) {
		t.Fatalf("the inbox answered %+v, want the delivery taken by the step the turn's own result started", answer)
	}
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
	r.quiet()
	// The block did arrive: the result the bridge passed over is the command's own.
	r.logged("ignoring the success result of the command Claude Code is running")
}

// A torn block — a `completed` row for a command that never started, a `started` row whose
// `completed` never came — leaves the bridge working: the stream is a real process's output, and
// a line that never arrives must not leave the bridge ignoring the result of every turn after it.
// A `started` row owes one init and one result, and the lines after those two are read as any
// other turn's, so the lost row costs the bridge that one block and nothing after it.
func TestATornCommandBlockLeavesALaterTurnWorking(t *testing.T) {
	for _, torn := range []struct{ name, stream string }{
		{"a completed row for a command that never started", commandBlockUnstarted},
		{"a started row whose completed never came", commandBlockUnfinished},
	} {
		t.Run(torn.name, func(t *testing.T) {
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

// A command still running when the bridge writes its next user message — its `started` read, its
// `completed` not — ends no step of the bridge's. An Envoy delivery or the daemon's prompt
// can start a turn inside the open block. The command's own result must not end that turn:
// a delivery answered errNotTaken is sent to the agent a second time, and a prompt_result
// written before its turn has run leaves the real turn to be read as one Claude Code started
// by itself.
//
// The fake writes the command's result before it reads the user message waiting on its stdin,
// which is one of the two orders Claude Code can write them in; the bridge's rule — spend the one
// result each `started` owes, close no block whose `completed` has not come — holds in either,
// since no line of the stream says when Claude Code took its stdin.
func TestACommandStillRunningEndsNoStepTheBridgeStarted(t *testing.T) {
	t.Run("an Envoy delivery arrives inside the block", func(t *testing.T) {
		r := newRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", commandBlockUnfinished)
		r.expect("agent_start", nil)
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
		// The block is open: its `started` row and its own `init` are read, and its own `result`
		// is the stream's last line, which the gate holds back.
		r.logged("ignoring the init of the command Claude Code is running")
		inbox := r.dialInbox()
		inbox.deliver("ev1", "held h1")
		r.expect("agent_start", nil)
		inbox.noAnswer()
		// The command's own result. Claude Code reads the delivery behind it, and answers it only
		// once the test releases h1, so no frame of the delivery's turn stands in the way here.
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
		r := newRig(t, "-p", "--resume", sessionID)
		r.prompt("p1", commandBlockUnfinished)
		r.expect("agent_start", nil)
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p1", "agentInvoked": true})
		r.logged("ignoring the init of the command Claude Code is running")
		r.prompt("p2", "held h2")
		r.expect("agent_start", nil)
		r.open()
		// p2's turn has not run, so neither its agent_end nor its prompt_result may come yet.
		r.quiet()
		r.logged("ignoring the success result of the command Claude Code is running")
		r.release("h2")
		r.expect("agent_end", nil)
		r.expect("prompt_result", map[string]any{"id": "p2", "agentInvoked": true})
	})
}

// A delivery that carries a person's pictures reaches Claude Code as the blocks claude-envoy
// wrote, picture and all, and is answered once Claude Code takes it: the echo's joined text
// blocks are the delivery's content, which the blocks carry unchanged.
func TestADeliveryWithPicturesIsSentAsItsBlocks(t *testing.T) {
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

// An inbox client still connected when the bridge stops (claude-envoy's channel server keeps one
// connection for every delivery, and may outlive Claude Code) neither holds the bridge's exit nor
// keeps its inbox's directory. Told to stop, the bridge states it exits within Grace +
// drainTimeout + inboxFlushTimeout + flushTimeout (Run), so a pane's shim, which kills it 5 s after
// stopping it, finds the inbox removed. The bridge runs on a stopClock raised to exactly that bound
// at the stop: each of its timers runs its full length, and a hold of the bridge's past the bound
// never ends, so a bridge whose exit waits for its client on its clock fails the row by name, and
// a machine that is merely slow, which moves no clock, does not. The row reads no wall time, by
// design: a hold on the wall clock (a read deadline set seconds ahead, a sleep) ends on its own,
// and the row cannot tell it from a slow machine without a wall-clock bound, which a loaded runner
// would race. TestTheBridgeWaitsOnlyOnItsClock (clockwaits_test.go) is the row that fails such a
// hold, by the package's types.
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
	// An answer proves the inbox accepted the connection and serves it, so its client is one the
	// inbox's close waits for: a malformed delivery is answered with its refusal.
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
	// The clock fires every timer of the stop as it is asked for, so a bridge that has not ended
	// waits on something else: a process, a pipe, a goroutine that is runnable but not yet run on a
	// loaded machine, or the wall clock. Only the last is a hold, and it leaves a goroutine of the
	// bridge's blocked in a sleep or a timed wait (heldOnTheWallClock), which no clock moves.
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

// A Claude Code that stops reading its stdin while it makes control requests fills the queue of
// the bridge's refusals: the bridge says so once, ends Claude Code, and exits with its inbox
// removed. (A shim that stops reading holds Claude Code's output back instead; cmd/legion's
// TestClaudeBridgeHoldsClaudeCodeWhileTheShimPauses.)
func TestAClaudeCodeThatStopsReadingEndsTheBridge(t *testing.T) {
	// A refusal repeats its request's id, so a long id fills the pipe within a few dozen refusals.
	controlRequest := `{"type":"control_request","request_id":"` + strings.Repeat("r", 1000) + `","request":{"subtype":"can_use_tool"}}`
	// The inbox is opened under the process TMPDIR, so the test places that directory, with room
	// for the inbox's socket.
	tmp := testtmp.Dir(t, InboxLongestPath)
	t.Setenv("TMPDIR", tmp)
	dir := t.TempDir()
	stream := filepath.Join(dir, "stream")
	if err := os.WriteFile(stream, []byte(strings.Repeat(controlRequest+"\n", 2*claudeQueueLength)), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, daemon := io.Pipe()
	t.Cleanup(func() { _ = daemon.Close() })
	logged := &lockedBuffer{}
	cfg := Config{Argv: []string{"/bin/sh", "-c", "cat " + shellprefix.Literal(stream) + "\nexec sleep 86400\n"}, Env: append(os.Environ(), "CLAUDE_CONFIG_DIR="+dir),
		SessionID: sessionID, Stdin: stdin, Stdout: io.Discard, Log: logged}
	type ended struct {
		code int
		err  error
	}
	done := make(chan ended, 1)
	go func() {
		code, err := Run(context.Background(), cfg)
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
	case <-time.After(waitBound(t)):
		// Claude Code still runs, unreaped, under a bridge that never ended.
		if match := regexp.MustCompile(`\(pid (\d+)\)`).FindStringSubmatch(logged.String()); match != nil {
			pid, _ := strconv.Atoi(match[1])
			_ = syscall.Kill(pid, syscall.SIGKILL)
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

// lockedBuffer is a log the bridge's goroutines write while a test reads it.
type lockedBuffer = testlog.Buffer

// deadlineMargin is how long before the test binary's deadline the fake's gate closes (gateWait).
// It is no longer than testwait.Margin: every wait of the rig (rigWait, waitBound) ends by
// testwait.Margin before that deadline, so none outlasts the gate.
const deadlineMargin = 30 * time.Second

// waitBound is the bound of a wait a test makes outside the rig's own (rigWait) for something the
// bridge or the fake Claude Code does: testwait.Remaining. Each of these waits is for a fact, so a
// step a loaded machine makes slow is waited for, and a fact that never comes fails its row by name
// within the span.
func waitBound(t *testing.T) time.Duration {
	return testwait.Remaining(t)
}

// gateWait is how long a replay waits for its gate (fakeClaudeGateDeadlineEnv): what is left of
// the test binary's deadline less deadlineMargin, and under -timeout 0 longer than any run. The
// rig takes it once, as it starts, and it must outlast every wait of the rig: each begins later
// and ends no later than that moment (rigWait, waitBound), so a test a loaded machine makes slow
// still opens the gate before it closes. A span taken at the rig's start could close the gate
// before a later wait gives up.
func gateWait(t *testing.T) time.Duration {
	return testwait.Bounded(t, 1<<60, deadlineMargin)
}

// rigWaitBound is how long one wait of the rig (waitFor, nextRaw, end, an inbox client's read and
// the rig's cleanup among them) waits for one fact of the bridge or the fake Claude Code. A fact
// that never comes then costs its test this long, not what is left of the test binary's deadline,
// which every later test's waits would find spent. It is four times the longer of unreadBound and
// initializeTimeout, the bridge's bounds that a wait of the rig sits through on the wall clock, so
// a step a loaded machine makes slow is still waited for.
const rigWaitBound = 4 * max(unreadBound, initializeTimeout)

// rigWait is the bound of one wait of the rig: rigWaitBound, or what is left of the test binary's
// deadline less deadlineMargin where that is sooner, and 0 where that is spent.
func rigWait(t *testing.T) time.Duration {
	return max(testwait.Bounded(t, rigWaitBound, deadlineMargin), 0)
}

// inboxPathOf is the inbox Claude Code was told, as the fake recorded it.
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

// The bridge's exit status is Claude Code's, and the shim closing the bridge's input ends it. The
// bridge gives Claude Code Grace to exit on its own once its input ended, and SIGTERMs it after; a
// stand-in a loaded machine makes slower than that would read as killed (143). So the bridge runs
// on a stopClock the row never raises: its Grace never passes, the status it reports is the
// stand-in's own exit, however late it comes, and a bridge that never passes on the input's end
// still fails the row by name.
func TestTheShimClosingInputEndsClaudeCode(t *testing.T) {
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
