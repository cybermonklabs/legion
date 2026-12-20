package acptap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agentEnv names the role a copy of this test binary plays as the tapped agent.
const agentEnv = "ACPTAP_TEST_AGENT"

// TestMain runs this binary as a test agent where agentEnv is set, and runs the tests otherwise.
// Only TestMain makes the agent of a copy a test starts: in a build of these tests without it, such
// a copy runs the tests, each of which starts copies that run them again. agentCommand refuses to
// start a copy in such a process (agentCopyRefusal), and
// TestACopyStartedAsTheTestAgentRunsAsTheAgent fails in such a build by name.
func TestMain(m *testing.M) {
	if role := os.Getenv(agentEnv); role != "" {
		os.Exit(testAgent(role))
	}
	os.Exit(m.Run())
}

// testAgent plays role on this process's stdin and stdout until stdin ends:
//   - "echo" writes every line back;
//   - "respond" answers each request (a frame with an id and a method) with an empty result;
//   - "stderr" writes "log line" to stderr and one frame to stdout, then waits for stdin to end;
//   - "exit3" exits 3 at once;
//   - "block" writes one frame, then sleeps an hour whatever stdin does, so only a signal ends it.
func testAgent(role string) int {
	in := bufio.NewReader(os.Stdin)
	switch role {
	case "echo":
		if _, err := io.Copy(os.Stdout, in); err != nil {
			return 1
		}
	case "respond":
		for {
			line, err := in.ReadBytes('\n')
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(line, &req) == nil && req.ID != nil && req.Method != "" {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", req.ID)
			}
			if err != nil {
				return 0
			}
		}
	case "stderr":
		fmt.Fprintln(os.Stderr, "log line")
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"x"}`)
		_, _ = io.Copy(io.Discard, in)
	case "exit3":
		return 3
	case "block":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"started"}`)
		time.Sleep(time.Hour)
	default:
		fmt.Fprintf(os.Stderr, "no test agent role %q\n", role)
		return 2
	}
	return 0
}

// agentCommand is the argv that runs this test binary as the test agent role. It fails t where
// agentCopyRefusal refuses.
func agentCommand(t *testing.T, role string) []string {
	t.Helper()
	if err := agentCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return []string{"env", agentEnv + "=" + role, os.Args[0]}
}

// agentCopyRefusal is why this process may start no copy of this test binary, nil when it may. A
// process that has agentEnv set was started as a test agent, and TestMain runs such a process as
// the agent, so one that runs the tests runs in a build without TestMain, and a copy started there
// would run the tests again.
func agentCopyRefusal() error {
	if role := os.Getenv(agentEnv); role != "" {
		return fmt.Errorf("this process has %s=%s, so a test started it as a test agent, but it runs the tests: this build of the tests has no TestMain that runs the agent, and a copy started here would run the tests again", agentEnv, role)
	}
	return nil
}

// agentCopyRefusal, which agentCommand asks before any copy starts, refuses a process that has
// agentEnv set and no other. While TestMain is in the build no copy reaches it, so this test is
// what holds the refusal.
func TestAProcessStartedAsTheTestAgentStartsNoCopy(t *testing.T) {
	t.Setenv(agentEnv, "")
	if err := agentCopyRefusal(); err != nil {
		t.Fatalf("with %s empty: %v, want no refusal", agentEnv, err)
	}
	t.Setenv(agentEnv, "echo")
	if err := agentCopyRefusal(); err == nil || !strings.Contains(err.Error(), agentEnv+"=echo") {
		t.Fatalf("with %s=echo: %v, want a refusal that names it", agentEnv, err)
	}
}

// A copy started with agentEnv=echo runs as the echo agent, -h among its arguments. In a build
// without TestMain the testing package reads -h before any test runs, prints its own flag usage
// and exits, so the copy echoes nothing, this test fails there by name, and the copy starts no copy
// of its own.
func TestACopyStartedAsTheTestAgentRunsAsTheAgent(t *testing.T) {
	t.Parallel()
	argv := append(agentCommand(t, "echo"), "-h")
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader("echoed\n")
	out, err := cmd.Output()
	if err != nil || string(out) != "echoed\n" {
		t.Fatalf("a copy started as the echo agent with -h: %v, stdout %q, want exit 0 and %q", err, out, "echoed\n")
	}
}

// Every line passes through byte for byte in both directions, the log holds each line once per
// direction in the order it passed, a line that is not JSON is logged as bad bytes, and the last
// record is the agent's exit.
func TestTapForwardsAndRecords(t *testing.T) {
	t.Parallel()
	lines := []string{`{"jsonrpc":"2.0","id":1,"method":"initialize"}`, `not json`, `{"jsonrpc":"2.0","method":"_x"}`}
	in := strings.Join(lines, "\n") + "\n"
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	var out, errb bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "echo")}, strings.NewReader(in), &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil (stderr %q)", code, err, errb.String())
	}
	if out.String() != in {
		t.Errorf("the client read %q, want %q", out.String(), in)
	}
	records := readLog(t, log)
	want := []string{"frame " + lines[0], "bad " + lines[1], "frame " + lines[2]}
	for _, dir := range []string{"c2a", "a2c"} {
		var got []string
		for _, r := range records {
			switch {
			case r.Dir != dir:
			case r.Frame != nil && r.Bad == nil:
				got = append(got, "frame "+string(r.Frame))
			case r.Bad != nil && r.Frame == nil:
				got = append(got, "bad "+string(r.Bad))
			default:
				got = append(got, fmt.Sprintf("frame %q and bad %q", r.Frame, r.Bad))
			}
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s records %q, want %q", dir, got, want)
		}
	}
	if n := len(records); n != 7 {
		t.Errorf("the log holds %d records, want 3 c2a, 3 a2c and the exit: %+v", n, records)
	}
	last := records[len(records)-1]
	if last.Dir != "exit" || last.Exit == nil || *last.Exit != 0 {
		t.Errorf("the last record is %+v, want the agent's exit 0", last)
	}
	for _, r := range records[:len(records)-1] {
		if r.TNs <= 0 || r.TNs > last.TNs {
			t.Errorf("a %s record has t_ns %d, want one after the start and no later than the exit's %d", r.Dir, r.TNs, last.TNs)
		}
	}
}

// A line far longer than any reader's default buffer passes whole, and is logged whole.
func TestTapForwardsALineOfAnyLength(t *testing.T) {
	t.Parallel()
	line := `{"jsonrpc":"2.0","method":"x","params":{"text":"` + strings.Repeat("a", 16<<20) + `"}}`
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	var out bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "echo")}, strings.NewReader(line+"\n"), &out, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil", code, err)
	}
	if out.String() != line+"\n" {
		t.Errorf("the client read %d bytes, want the %d-byte line and its newline", out.Len(), len(line))
	}
	frames := 0
	for _, r := range readLog(t, log) {
		if r.Dir != "exit" && string(r.Frame) != line {
			t.Errorf("a %s record holds %d bytes of frame and %d bad, want the %d-byte line", r.Dir, len(r.Frame), len(r.Bad), len(line))
		}
		if r.Frame != nil {
			frames++
		}
	}
	if frames != 2 {
		t.Errorf("the log holds %d frames, want the line once each way", frames)
	}
}

// An injection fires once, right after the agent's answer to the first request of its method
// reaches the client, and before anything else the agent says. Its frames name the session of
// that request where they hold the placeholder.
func TestTapInjectsOnceAfterResponse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "inject.jsonl")
	frames := `{"jsonrpc":"2.0","method":"_dev.theorem.legion/turn_ended","params":{"sessionId":"${sessionId}"}}` + "\n\n" +
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"child-1","update":{}}}` + "\n"
	if err := os.WriteFile(file, []byte(frames), 0o600); err != nil {
		t.Fatal(err)
	}
	inject, err := ParseInject("after-response:session/prompt=" + file)
	if err != nil {
		t.Fatalf("ParseInject: %v", err)
	}
	in := `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"sessionId":"s-\"2"}}` + "\n" +
		`{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"s-3"}}` + "\n"
	log := filepath.Join(dir, "tap.jsonl")
	var out, errb bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "respond"), Injects: []Inject{inject}}, strings.NewReader(in), &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil (stderr %q)", code, err, errb.String())
	}
	injected := []string{
		`{"jsonrpc":"2.0","method":"_dev.theorem.legion/turn_ended","params":{"sessionId":"s-\"2"}}`,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"child-1","update":{}}}`,
	}
	want := `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"result":{}}` + "\n" +
		strings.Join(injected, "\n") + "\n" +
		`{"jsonrpc":"2.0","id":3,"result":{}}` + "\n"
	if out.String() != want {
		t.Errorf("the client read\n%s\nwant\n%s", out.String(), want)
	}
	var inj []string
	for _, r := range readLog(t, log) {
		if r.Dir == "inj" {
			inj = append(inj, string(r.Frame))
		}
	}
	if strings.Join(inj, "\n") != strings.Join(injected, "\n") {
		t.Errorf("inj records %q, want the injected frames %q", inj, injected)
	}
}

// The agent's stderr goes to the tap's stderr, so the client's stdout carries the agent's frames
// alone.
func TestTapKeepsStdoutClean(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	var out, errb bytes.Buffer
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "stderr")}, strings.NewReader(""), &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("Run = %d, %v; want 0, nil (stderr %q)", code, err, errb.String())
	}
	if want := `{"jsonrpc":"2.0","method":"x"}` + "\n"; out.String() != want {
		t.Errorf("the client read %q, want only %q", out.String(), want)
	}
	if !strings.Contains(errb.String(), "log line") {
		t.Errorf("the tap's stderr is %q, want the agent's %q", errb.String(), "log line")
	}
}

// Run answers the agent's exit code, and the log's last record holds it.
func TestTapAnswersTheAgentsExitCode(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	code, err := Run(testContext(t), Config{Log: log, Command: agentCommand(t, "exit3")}, strings.NewReader(""), io.Discard, io.Discard)
	if err != nil || code != 3 {
		t.Fatalf("Run = %d, %v; want 3, nil", code, err)
	}
	records := readLog(t, log)
	if last := records[len(records)-1]; last.Dir != "exit" || last.Exit == nil || *last.Exit != 3 {
		t.Errorf("the last record is %+v, want the agent's exit 3", last)
	}
}

// When Run's context ends, the agent is sent SIGTERM, not killed: Run answers 143, as a shell
// would for an agent SIGTERM ended, within stopDelay, and the log's last record holds 143.
func TestTapSendsTheAgentSIGTERMWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "tap.jsonl")
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	out, in := io.Pipe()
	var cancelled time.Time
	go func() {
		// The agent's first frame says it runs; the rest is drained so the tap never blocks.
		r := bufio.NewReader(out)
		if _, err := r.ReadBytes('\n'); err == nil {
			cancelled = time.Now()
			cancel()
		}
		_, _ = io.Copy(io.Discard, r)
	}()
	code, err := Run(ctx, Config{Log: log, Command: agentCommand(t, "block")}, strings.NewReader(""), in, io.Discard)
	returned := time.Now()
	_ = in.Close()
	if err != nil || code != 143 {
		t.Fatalf("Run = %d, %v; want 143 (SIGTERM), nil", code, err)
	}
	if cancelled.IsZero() {
		t.Fatal("the agent's first frame never reached the client")
	}
	if took := returned.Sub(cancelled); took >= stopDelay {
		t.Errorf("Run returned %v after its context ended, want under stopDelay (%v)", took, stopDelay)
	}
	records := readLog(t, log)
	if last := records[len(records)-1]; last.Dir != "exit" || last.Exit == nil || *last.Exit != 143 {
		t.Errorf("the last record is %+v, want the agent's exit 143", last)
	}
}

// testContext ends with the test, or a minute in, so a tap that never returns fails the test rather
// than the package's deadline.
func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// readLog is the tap's log at path, one record a line.
func readLog(t *testing.T, path string) []Record {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []Record
	for line := range bytes.Lines(data) {
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		records = append(records, r)
	}
	if len(records) == 0 {
		t.Fatalf("the log %s holds no record", path)
	}
	return records
}
