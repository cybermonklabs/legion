package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The command's refusals come before anything starts, each naming what is missing, as a usage error.
func TestClaudeBridgeRefusesWhatItCannotRun(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it runs `legion claude-bridge` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("DISPATCH_URL", "")
	t.Setenv("LEGION_ROLE", "implementer")
	t.Setenv("LEGION_ISSUE", "ACME-7")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "no claude command to run after --"},
		{[]string{"--", "claude", "-p"}, "exactly one --session-id or --resume"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"legion", "claude-bridge"}, tc.args...), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), tc.want) || !strings.Contains(stderr.String(), claudeBridgeUsage) {
			t.Errorf("claude-bridge %q = %d %q, want 2 naming %q and the usage", tc.args, code, stderr.String(), tc.want)
		}
	}
}

// A claude that cannot be started is the bridge's failure, exit 1, naming it.
func TestClaudeBridgeNamesAClaudeItCannotStart(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it runs `legion claude-bridge` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("DISPATCH_URL", "")
	// The bridge opens its inbox under the process TMPDIR, so a test that runs it in-process
	// places that directory itself, with room for the inbox's socket.
	t.Setenv("TMPDIR", testtmp.Dir(t, claudebridge.InboxLongestPath))
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "claude-bridge", "--", "/nonexistent/claude", "--resume", "s"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "start /nonexistent/claude") {
		t.Errorf("claude-bridge with no claude = %d %q", code, stderr.String())
	}
}

// Where its shim named its parent and the flag still reads dumpable after the clear, the bridge
// refuses to start, exit 1, naming what it read and its shim, and goes no further: it never starts
// the Claude Code it was given, so it opens no journal and no session connection. The kernel never
// refuses the clear, so dumpableAfterClearing stands for one that read 1. The control, the same
// start where the flag reads 0, goes on to start that Claude Code and names its failure. A named
// parent that is no pid refuses the start before any clear.
func TestClaudeBridgeRefusesToStartWhenItCannotBecomeNotDumpable(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process and the package variable
	// dumpableAfterClearing; it runs `legion claude-bridge` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("DISPATCH_URL", "")
	t.Setenv("TMPDIR", testtmp.Dir(t, claudebridge.InboxLongestPath))
	previous := dumpableAfterClearing
	t.Cleanup(func() { dumpableAfterClearing = previous })
	shim := strconv.Itoa(os.Getppid())
	for _, tc := range []struct {
		name, parent string
		reads, calls int
		want, absent string
	}{
		{"the flag still reads 1", shim, 1, 1,
			fmt.Sprintf("prctl(PR_GET_DUMPABLE) read 1 after prctl(PR_SET_DUMPABLE, 0) in process %d, whose parent %s is its shim, so the launcher would refuse its session connection", os.Getpid(), shim),
			"start /nonexistent/claude"},
		{"the flag reads 0", shim, 0, 1, "start /nonexistent/claude", "PR_GET_DUMPABLE"},
		{"a parent that is no pid", "shim", 0, 0, shimwire.NotDumpableParentVariable + ` is "shim", not a pid`, "start /nonexistent/claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(shimwire.NotDumpableParentVariable, tc.parent)
			calls := 0
			dumpableAfterClearing = func() (int, error) {
				calls++
				return tc.reads, nil
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"legion", "claude-bridge", "--", "/nonexistent/claude", "--resume", "s"}, &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), tc.absent) || calls != tc.calls {
				t.Errorf("claude-bridge = %d %q after %d clears; want exit 1 naming %q and not %q, after %d clears", code, stderr.String(), calls, tc.want, tc.absent, tc.calls)
			}
		})
	}
}

// A tmux pane's processes get SIGHUP when the pane or its server goes (kill-pane, kill-server):
// the bridge ends then as it ends on SIGTERM, stopping Claude Code and removing its inbox's
// directory, so nothing it made stays in TMPDIR.
func TestClaudeBridgeRemovesItsInboxWhenHungUp(t *testing.T) {
	t.Parallel()
	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	p := startClaudeBridge(t, "touch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n", stdout)
	state, left := p.hangUp()
	// Claude Code's status is the bridge's: the stand-in ended by the bridge's SIGTERM.
	if code := state.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("the bridge given SIGHUP ended %v, want exit %d, Claude Code's status once SIGTERM ended it:\n%s",
			state, 128+int(syscall.SIGTERM), p.logged())
	}
	if len(left) > 0 {
		t.Errorf("the bridge given SIGHUP left %q in TMPDIR", left)
	}
}

// The bridge reports the Sends it holds to Dispatch as its own Claude Code session, with the
// pane's credential: a bridge that ends reports its held count back to 0 before it exits.
func TestClaudeBridgeReportsItsHeldCountToDispatch(t *testing.T) {
	t.Parallel()
	type report struct{ method, path, auth, body string }
	reports := make(chan report, 8)
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reports <- report{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body)}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(dispatch.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("the-pane-bearer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	p := startClaudeBridge(t, "touch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n", stdout,
		"DISPATCH_URL="+dispatch.URL, "DISPATCH_TOKEN_FILE="+token, "DISPATCH_TOKEN_BROKER=")
	p.hangUp()
	select {
	case got := <-reports:
		var body struct {
			Count  *int   `json:"count"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(got.body), &body); err != nil || got.method != http.MethodPost ||
			got.path != "/api/v2/agents/s/held-reports" || got.auth != "Bearer the-pane-bearer" ||
			body.Count == nil || *body.Count != 0 || body.Reason != "" {
			t.Errorf("Dispatch got %+v, want the session's held count 0 posted as session s with the pane's bearer:\n%s", got, p.logged())
		}
	default:
		t.Errorf("Dispatch got no held report before the bridge exited:\n%s", p.logged())
	}
}

// The shim dies with its pane, so the bridge's stdout has no reader through its shutdown, while
// Claude Code's last lines are still read and answered: a frame the bridge writes then fails, is
// logged, and ends nothing, rather than SIGPIPE ending the bridge before it removes its inbox.
func TestClaudeBridgeOutlivesTheShimItsPaneTookWithIt(t *testing.T) {
	t.Parallel()
	// The stand-in answers the bridge's SIGTERM with a tool call, which the bridge shows on the pane
	// with a frame to the shim.
	toolCall := filepath.Join(t.TempDir(), "tool-call.json")
	if err := os.WriteFile(toolCall, []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := startClaudeBridge(t, "trap "+shellprefix.Literal("kill $!; cat "+shellprefix.Literal(toolCall)+"; exit 0")+" TERM\n"+
		"sleep 86400 >/dev/null &\ntouch \"$CLAUDE_STANDIN_READY\"\nwait\n", goneShim(t))
	state, left := p.hangUp()
	if code := state.ExitCode(); code != 0 || !strings.Contains(p.logged(), "could not write to the shim") {
		t.Errorf("the bridge given SIGHUP with no shim ended %v, want exit 0, Claude Code's status, after logging the frame it could not write:\n%s", state, p.logged())
	}
	if len(left) > 0 {
		t.Errorf("the bridge given SIGHUP with no shim left %q in TMPDIR", left)
	}
}

// The real child reports the grace it used after SIGTERM. A finite budget below the product grace
// takes programbound's margin back as the budget startClaudeBridge gives from testwait.Remaining
// does, so the grace is that budget less the time the bridge took to arm its kill wait.
func TestClaudeBridgeChildBudgetUsesProgramboundMargin(t *testing.T) {
	t.Parallel()
	budget := min(claudebridge.Grace/2, testwait.Remaining(t)/2)
	stdout := goneShim(t)
	t.Cleanup(func() { _ = stdout.Close() })
	start := time.Now()
	p := startClaudeBridgeWithBudget(t, "trap '' TERM\ntouch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n", stdout, budget)
	state, _ := p.hangUp()
	if code := state.ExitCode(); code != 128+int(syscall.SIGKILL) {
		t.Fatalf("the bridge ended %v, want SIGKILL's exit %d after the child ignored SIGTERM:\n%s",
			state, 128+int(syscall.SIGKILL), p.logged())
	}
	var reported string
	for _, line := range strings.Split(p.logged(), "\n") {
		if rest, ok := strings.CutPrefix(line, "[claude-bridge] Claude Code is still running "); ok {
			if value, ok := strings.CutSuffix(rest, " after SIGTERM; killing it"); ok {
				reported = value
				break
			}
		}
	}
	grace, err := time.ParseDuration(reported)
	if err != nil {
		t.Fatalf("the bridge child's reported grace %q does not parse: %v:\n%s", reported, err, p.logged())
	}
	least := budget - time.Since(start)
	t.Logf("the bridge child had budget %s and reported grace %s; raw child stream:\n%s", budget, grace, p.logged())
	if grace > budget || grace < least || grace >= claudebridge.Grace {
		t.Errorf("the bridge child used grace %s, want at least %s, its %s budget less the time since its start, at most that budget and less than the product's %s:\n%s",
			grace, least, budget, claudebridge.Grace, p.logged())
	}
}

// Claude Code ends a turn and exits before the shim has read any of it: the bridge waits for the
// shim to read every frame, the turn's agent_end among them, whole, and exits as Claude Code did.
func TestClaudeBridgeExitsOnceTheShimHasReadEveryFrame(t *testing.T) {
	t.Parallel()
	turn := filepath.Join(t.TempDir(), "turn")
	content := strings.Repeat("x", 256<<10)
	if err := os.WriteFile(turn, []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"WAITING on CI"},`+
		`{"type":"tool_use","id":"t1","name":"Write","input":{"content":"`+content+`"}}]}}`+"\n"+
		`{"type":"result","subtype":"success","is_error":false}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shim, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer shim.Close()
	// The stand-in takes the turn's prompt, reports it started as Claude Code does, answers it, and
	// exits 0. Without the started row, a result that names no input is another turn's.
	p := startClaudeBridge(t, "touch \"$CLAUDE_STANDIN_READY\"\nread -r prompt\n"+
		"uuid=${prompt#*\\\"uuid\\\":\\\"}\nuuid=${uuid%%\\\"*}\n"+
		`printf '{"type":"command_lifecycle","command_uuid":"%s","state":"started"}\n' "$uuid"`+"\n"+
		"cat "+shellprefix.Literal(turn)+"\n", stdout)
	p.send(shimwire.Prompt{ID: "p1", DeliveryID: "d-p1", Message: "go"})
	// The shim reads nothing until the bridge has logged Claude Code's exit, so the turn's frames,
	// the 256 KiB one more than a pipe holds, are still unread when Claude Code has gone.
	p.await("the bridge logging Claude Code's exit", func() bool {
		return strings.Contains(p.logged(), "Claude Code exited with status 0")
	})
	var read bytes.Buffer
	if _, err := read.ReadFrom(shim); err != nil {
		t.Fatalf("read the bridge's frames: %v", err)
	}
	state, left := p.exit("Claude Code's exit")
	if code := state.ExitCode(); code != 0 {
		t.Errorf("the bridge ended %v, want exit 0, Claude Code's:\n%s", state, p.logged())
	}
	var types []string
	for i, line := range strings.Split(strings.TrimSuffix(read.String(), "\n"), "\n") {
		var frame struct {
			Type string `json:"type"`
			Args struct {
				Content string `json:"content"`
			} `json:"args"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("frame %d (%d bytes) is not whole: %v\n%s", i, len(line), err, p.logged())
		}
		if frame.Type == "tool_execution_start" && frame.Args.Content != content {
			t.Errorf("the tool call's frame carries %d bytes of content, want %d", len(frame.Args.Content), len(content))
		}
		types = append(types, frame.Type)
	}
	if want := []string{"response", "agent_start", "tool_execution_start", "agent_end", "prompt_result"}; !slices.Equal(types, want) {
		t.Errorf("the shim read frames %q, want %q:\n%s", types, want, p.logged())
	}
	if len(left) > 0 {
		t.Errorf("the bridge left %q in TMPDIR", left)
	}
}

// goneShim is a pipe whose reader is already closed: the bridge's stdout once its pane's shim died.
func goneShim(t *testing.T) *os.File {
	t.Helper()
	shim, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = shim.Close()
	return stdout
}

// The bridge's own lines pass the URL rule. A turn's outcome that cannot be reported is logged
// through redact.RequestError, for the report's route under the daemon's URL as the pane names it
// (LEGION_DAEMON_URL), user name and query included: the line holds redact.RequestError's text for
// that route and the dial's error, and neither the user name nor the query reaches the pane.
func TestClaudeBridgeLogsNoURLCredentials(t *testing.T) {
	t.Parallel()
	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	// A port nothing listens on, so the report's post fails at its dial.
	const daemon = "127.0.0.1:1"
	daemonURL := "http://legion-reader@" + daemon + "/daemon?token=planted-query-token-3"
	bootToken := filepath.Join(t.TempDir(), "boot-token")
	if err := os.WriteFile(bootToken, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The stand-in starts a turn of its own and ends it, which the bridge reports, and waits.
	p := startClaudeBridge(t, "touch \"$CLAUDE_STANDIN_READY\"\n"+
		`printf '%s\n' '{"type":"system","subtype":"init"}' '{"type":"result","subtype":"success","is_error":false}'`+"\n"+
		"exec sleep 86400\n", stdout,
		"LEGION_DAEMON_URL="+daemonURL,
		"LEGION_BOOT_TOKEN_FILE="+bootToken, "LEGION_GENERATION=4")
	p.await("the failed report logged", func() bool {
		return strings.Contains(p.logged(), "could not report the outcome of turn 1")
	})
	p.hangUp()
	logged := p.logged()
	// The rule's own text for the failure, read from the rule and never written out here, for the
	// route the bridge posts to (internal/claudebridge's turnReports.url): the route, then the
	// dial's error, which begins with the address it dialed.
	route := daemonURL + "/legion/v1/claims/turn-outcome"
	if want := redact.RequestError("the daemon", route, errors.New("dial tcp "+daemon+": ")).Error(); !strings.Contains(logged, want) {
		t.Errorf("the bridge logged:\n%s\nwant the report's failure naming %s", logged, want)
	}
	for _, credential := range []string{"legion-reader", "planted-query-token-3"} {
		if strings.Contains(logged, credential) {
			t.Errorf("the bridge logged:\n%s\nwhich holds %q", logged, credential)
		}
	}
}

// claudeBridgeProcess is `legion claude-bridge` run as a process of its own (this package's test
// binary as the real `legion`) on a stand-in Claude Code: a shell script that ignores its arguments
// and touches $CLAUDE_STANDIN_READY once it is ready for the bridge's signals.
type claudeBridgeProcess struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan struct{}
	tmp    string
	stderr string
}

// startClaudeBridge starts the bridge on the stand-in script with stdout as its stdout and env
// added to its environment, and returns once its inbox is open and Claude Code is ready. It takes
// stdout from its caller and closes this process's copy as it returns, once the bridge holds its
// own, so a reader of the other end reads to its end when the bridge exits. A setup failure closes
// it too: t.Fatal ends the goroutine with runtime.Goexit, which runs deferred calls.
func startClaudeBridge(t *testing.T, script string, stdout *os.File, env ...string) *claudeBridgeProcess {
	t.Helper()
	defer stdout.Close()
	var budget time.Duration
	if _, finite := t.Deadline(); finite {
		budget = testwait.Remaining(t)
	}
	return startClaudeBridgeWithBudget(t, script, stdout, budget, env...)
}

// startClaudeBridgeWithBudget starts a child with budget left after programbound's margin is
// subtracted. Zero keeps the inherited bounds. The child's span is testwait.DefaultSpan, which no
// budget here is longer than, so each bound the child takes is what is left of its budget. The
// caller owns stdout's cleanup.
func startClaudeBridgeWithBudget(t *testing.T, script string, stdout *os.File, budget time.Duration, env ...string) *claudeBridgeProcess {
	t.Helper()
	// Capture the deadline before setup spends any of the supplied budget.
	var deadline time.Time
	if budget != 0 {
		deadline = time.Now().Add(budget + programbound.Margin)
	}
	dir := t.TempDir()
	// The bridge runs under a TMPDIR of the test's own, with room for its inbox's socket.
	p := &claudeBridgeProcess{t: t, tmp: testtmp.Dir(t, claudebridge.InboxLongestPath),
		stderr: filepath.Join(dir, "stderr"), exited: make(chan struct{})}
	claude := filepath.Join(dir, "claude")
	// Every stand-in is resumed. Reply before the script takes a prompt, writes its own
	// turn, or deliberately stops reading to exercise a blocked bridge write.
	const initialize = `IFS= read -r initialize || exit 3
case "$initialize" in
  *'"subtype":"initialize"'*'"request_id":"'*)
    request_id=${initialize#*\"request_id\":\"}
    request_id=${request_id%%\"*}
    printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$request_id"
    ;;
  *) exit 3 ;;
esac
`
	if err := execfile.Write(claude, []byte("#!/bin/sh\n"+initialize+script), 0o755); err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(p.stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	ready := filepath.Join(dir, "ready")
	p.cmd = exec.Command(legionCopy(t), "claude-bridge", "--", claude, "--resume", "s")
	p.cmd.Env = append(os.Environ(), testMainEnv+"=1", "TMPDIR="+p.tmp, "CLAUDE_CONFIG_DIR="+t.TempDir(),
		"LEGION_ROLE=implementer", "LEGION_ISSUE=ACME-7", "CLAUDE_STANDIN_READY="+ready,
		// The pod's own Dispatch is no test's: a test that wants the bridge's held reports names one.
		"DISPATCH_URL=")
	if !deadline.IsZero() {
		p.cmd.Env = append(p.cmd.Env, testDeadlineEnv+"="+deadline.Format(time.RFC3339Nano), testSpanEnv+"="+testwait.DefaultSpan.String())
	}
	p.cmd.Env = append(p.cmd.Env, env...)
	p.cmd.Stdout, p.cmd.Stderr = stdout, stderr
	// Its own process group, so the cleanup kills Claude Code with it whatever the bridge did.
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.stdin.Close() })
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("start claude-bridge: %v", err)
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.exited
	})
	p.await("its inbox open and Claude Code ready", func() bool {
		entries, err := os.ReadDir(p.tmp)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		inboxOpen := false
		for _, entry := range entries {
			if matched, _ := filepath.Match("legion-claude-*", entry.Name()); !matched {
				continue
			}
			if _, err := os.Stat(filepath.Join(p.tmp, entry.Name(), "inbox.sock")); err == nil {
				inboxOpen = true
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
		_, err = os.Stat(ready)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil && inboxOpen
	})
	return p
}

func (p *claudeBridgeProcess) logged() string {
	raw, _ := os.ReadFile(p.stderr)
	return string(raw)
}

// await waits until ok holds, failing the test if the bridge exits first. Its one bound is
// testwait.Remaining, so a step a loaded machine makes slow passes and an ok that never holds still
// fails, naming what it waited for, before go test's -timeout panics.
func (p *claudeBridgeProcess) await(what string, ok func() bool) {
	p.t.Helper()
	deadline := time.After(testwait.Remaining(p.t))
	for !ok() {
		select {
		case <-p.exited:
			p.t.Fatalf("the bridge exited (%v) before %s:\n%s", p.cmd.ProcessState, what, p.logged())
		case <-deadline:
			p.t.Fatalf("not %s before its testwait bound expired:\n%s", what, p.logged())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// send writes f to the bridge's stdin, as the shim forwards a daemon frame.
func (p *claudeBridgeProcess) send(f shimwire.Frame) {
	p.t.Helper()
	line, err := json.Marshal(f)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		p.t.Fatal(err)
	}
}

// hangUp gives the bridge SIGHUP and waits for it to exit (exit).
func (p *claudeBridgeProcess) hangUp() (*os.ProcessState, []string) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		p.t.Fatal(err)
	}
	return p.exit("SIGHUP")
}

// exit waits, under testwait.Remaining, for the bridge to exit after what ended it; it answers how
// the bridge exited and what it left of its inbox in TMPDIR.
func (p *claudeBridgeProcess) exit(after string) (*os.ProcessState, []string) {
	p.t.Helper()
	select {
	case <-p.exited:
	case <-time.After(testwait.Remaining(p.t)):
		p.t.Fatalf("the bridge did not exit after %s before its testwait bound expired:\n%s", after, p.logged())
	}
	entries, err := os.ReadDir(p.tmp)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		p.t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		if matched, _ := filepath.Match("legion-claude-*", entry.Name()); matched {
			left = append(left, filepath.Join(p.tmp, entry.Name()))
		}
	}
	return p.cmd.ProcessState, left
}
