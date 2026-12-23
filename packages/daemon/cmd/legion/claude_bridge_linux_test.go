package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// startClaudeBridge closes the stdout it takes even when its Remaining read fails, which happens
// to a test with no more than testwait.Margin left, before any bridge process exists. The test
// runs again as a child whose deadline is that margin away. Just before it calls
// startClaudeBridge, the child logs that no more than the margin is left, so the parent knows the
// setup failed at that read and not at a later step; the child's cleanup checks that the stdout
// it handed over is closed.
func TestClaudeBridgeClosesCallerStdoutOnSetupFailure(t *testing.T) {
	t.Parallel()
	const childEnv = "LEGION_TEST_BRIDGE_SETUP_FAILURE"
	const closed = "the caller's stdout closed after setup failed"
	const returned = "startClaudeBridge returned instead of failing at its Remaining read"
	const atRead = "no more than testwait.Margin is left as the child calls startClaudeBridge"
	if os.Getenv(childEnv) == "1" {
		stdout, err := os.Create(filepath.Join(t.TempDir(), "bridge-stdout"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := stdout.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("the caller's stdout is still open after setup failed: %v", err)
				return
			}
			t.Log(closed)
		})
		if deadline, finite := t.Deadline(); !finite || time.Until(deadline) > testwait.Margin {
			t.Fatalf("the child's deadline %s (finite %t) leaves more than testwait.Margin (%s), so startClaudeBridge's Remaining read would not fail",
				deadline.Format(time.RFC3339Nano), finite, testwait.Margin)
		}
		t.Log(atRead)
		startClaudeBridge(t, "", stdout)
		t.Fatal(returned)
	}
	child := exec.Command(legionCopy(t), "-test.run=^TestClaudeBridgeClosesCallerStdoutOnSetupFailure$",
		"-test.timeout="+testwait.Margin.String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	output, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
		strings.Contains(string(output), returned) ||
		!strings.Contains(string(output), atRead) ||
		!strings.Contains(string(output), closed) {
		t.Fatalf("the child must fail at startClaudeBridge's Remaining read with its stdout closed (%v):\n%s", err, output)
	}
}

// startClaudeBridge in a test binary under -timeout 0 hands the bridge no deadline, so the bridge
// waits the product's grace.
func TestClaudeBridgeWithoutATestDeadlineKeepsProductGrace(t *testing.T) {
	t.Parallel()
	const childEnv = "LEGION_TEST_BRIDGE_NO_DEADLINE"
	const livenessEnv = "LEGION_TEST_BRIDGE_NO_DEADLINE_LIVENESS"
	pidFile := os.Getenv(childEnv)
	probe := pidFile != ""
	var liveness time.Time
	if probe {
		if deadline, finite := t.Deadline(); finite {
			t.Fatalf("the no-deadline fixture has a test deadline %s", deadline)
		}
		var err error
		liveness, err = time.Parse(time.RFC3339Nano, os.Getenv(livenessEnv))
		if err != nil || liveness.IsZero() {
			t.Fatalf("the no-deadline fixture has no parent-derived liveness deadline: %v", err)
		}
	} else {
		if _, finite := t.Deadline(); !finite {
			t.Skip("this test binary runs with -timeout 0, so it has no deadline to bound the copy it would run under -timeout 0")
		}
		liveness = time.Now().Add(testwait.Remaining(t) / 2)
		dir := testtmp.Dir(t, claudebridge.InboxLongestPath)
		pidFile = filepath.Join(dir, "bridge.pid")
	}

	copy := legionCopy(t)
	selector := childEnv + "=" + pidFile
	killGroup := func(pid int) {
		environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
		if err != nil || !standInRuns(pid, copy) ||
			!strings.Contains("\x00"+string(environ), "\x00"+selector+"\x00") {
			return
		}
		group, err := syscall.Getpgid(pid)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil || pid <= 1 || group != pid || group == syscall.Getpgrp() {
			t.Errorf("refusing to kill pid %d without its own process group (group %d: %v)", pid, group, err)
			return
		}
		if err := syscall.Kill(-group, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill the no-deadline fixture's process group %d: %v", group, err)
		}
	}
	bridgeParent := os.Getpid()
	killBridge := func() bool {
		if pid, ok := standInPID(pidFile); ok {
			killGroup(pid)
			return true
		}
		tasks, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", bridgeParent))
		for _, task := range tasks {
			children, err := os.ReadFile(task)
			if err != nil {
				continue
			}
			for _, child := range strings.Fields(string(children)) {
				pid, err := strconv.Atoi(child)
				if err == nil && standInRuns(pid, "claude-bridge") {
					killGroup(pid)
					return true
				}
			}
		}
		return false
	}

	if probe {
		timer := time.NewTimer(time.Until(liveness))
		finished, guarded := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() {
			timer.Stop()
			close(finished)
			<-guarded
			killBridge()
		})
		go func() {
			defer close(guarded)
			select {
			case <-finished:
				return
			case <-timer.C:
			}
			t.Errorf("the no-deadline bridge fixture did not complete by its parent's liveness deadline %s", liveness)
			tick := time.NewTicker(testwait.Poll)
			defer tick.Stop()
			for !killBridge() {
				select {
				case <-finished:
					return
				case <-tick.C:
				}
			}
		}()
		p := startClaudeBridge(t, "printf '%s\\n' \"$PPID\" > \"$CLAUDE_STANDIN_BRIDGE_PID\"\n"+
			"trap '' TERM\ntouch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n",
			goneShim(t), "CLAUDE_STANDIN_BRIDGE_PID="+pidFile)
		state, _ := p.hangUp()
		if code := state.ExitCode(); code != 128+int(syscall.SIGKILL) {
			t.Fatalf("the no-deadline bridge ended %v, want SIGKILL's exit %d after the child ignored SIGTERM:\n%s",
				state, 128+int(syscall.SIGKILL), p.logged())
		}
		want := fmt.Sprintf("Claude Code is still running %v after SIGTERM; killing it", claudebridge.Grace)
		if !strings.Contains(p.logged(), want) {
			t.Errorf("the no-deadline bridge did not report the product grace %q:\n%s", want, p.logged())
		}
		return
	}

	dir := filepath.Dir(pidFile)
	printed, err := os.Create(filepath.Join(dir, "fixture-output"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = printed.Close() })
	child := exec.Command(copy, "-test.run=^TestClaudeBridgeWithoutATestDeadlineKeepsProductGrace$",
		"-test.timeout=0", "-test.v")
	child.Env = append(os.Environ(), selector, livenessEnv+"="+liveness.Format(time.RFC3339Nano), "TMPDIR="+dir)
	child.Stdout, child.Stderr = printed, printed
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	exited := make(chan struct{})
	var waitErr error
	t.Cleanup(func() {
		killBridge()
		if child.Process == nil {
			return
		}
		select {
		case <-exited:
			return
		default:
		}
		left := testwait.Remaining(t)
		end := time.Now().Add(left)
		select {
		case <-exited:
			return
		case <-time.After(left / 2):
		}
		killGroup(child.Process.Pid)
		select {
		case <-exited:
		case <-time.After(time.Until(end)):
			t.Error("the no-deadline test copy was not reaped within the cleanup's span")
		}
	})
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	bridgeParent = child.Process.Pid
	go func() {
		waitErr = child.Wait()
		close(exited)
	}()
	testwait.Receive(t, "the no-deadline bridge fixture to exit after its product grace", exited)
	output, err := os.ReadFile(printed.Name())
	if waitErr != nil || err != nil ||
		!strings.Contains(string(output), "--- PASS: TestClaudeBridgeWithoutATestDeadlineKeepsProductGrace (") {
		t.Fatalf("the no-deadline bridge fixture did not pass (%v; read output: %v):\n%s", waitErr, err, output)
	}
}

// The bridge blocked writing Claude Code a prompt it never reads, with no shim reading its frames:
// SIGHUP still ends Claude Code, and the bridge exits and removes its inbox, whether its input has
// ended first or is still open.
func TestClaudeBridgeEndsAClaudeCodeItIsBlockedWritingTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		inputEnds bool
	}{{"input ended", true}, {"input open", false}} {
		t.Run(tc.name, func(t *testing.T) {
			p := startClaudeBridge(t, "touch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n", goneShim(t))
			p.blockOnAPrompt()
			if tc.inputEnds {
				_ = p.stdin.Close()
			}
			state, left := p.hangUp()
			if code := state.ExitCode(); code != 128+int(syscall.SIGTERM) {
				t.Errorf("the bridge ended %v, want exit %d, Claude Code's status once SIGTERM ended it:\n%s",
					state, 128+int(syscall.SIGTERM), p.logged())
			}
			if len(left) > 0 {
				t.Errorf("the bridge left %q in TMPDIR", left)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
// The shim goes, both its pipes closed, while the bridge is blocked writing Claude Code a prompt it
// never reads and a daemon frame follows the prompt: the end of the bridge's input alone, with no
// signal, ends Claude Code, and the bridge exits and removes its inbox.
func TestClaudeBridgeEndsWithItsInputWhileBlockedWritingToClaudeCode(t *testing.T) {
	t.Parallel()
	p := startClaudeBridge(t, "touch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n", goneShim(t), productBoundsEnv)
	p.blockOnAPrompt()
	p.send(shimwire.GetState{ID: "s1"})
	_ = p.stdin.Close()
	state, left := p.exit("its input ending")
	if code := state.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("the bridge ended %v, want exit %d, Claude Code's status once SIGTERM ended it:\n%s",
			state, 128+int(syscall.SIGTERM), p.logged())
	}
	if len(left) > 0 {
		t.Errorf("the bridge left %q in TMPDIR", left)
	}
}

// If this test fails because it is brittle, delete it.
// The shim alive but no longer reading, a frame larger than a pipe holds unread: SIGHUP still ends
// Claude Code, and the bridge exits and removes its inbox, saying it leaves that frame unwritten.
func TestClaudeBridgeEndsWithItsFramesUnread(t *testing.T) {
	t.Parallel()
	shim, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer shim.Close()
	toolCall := filepath.Join(t.TempDir(), "tool-call.json")
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Write","input":{"content":"` +
		strings.Repeat("x", 256<<10) + `"}}]}}` + "\n"
	if err := os.WriteFile(toolCall, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	p := startClaudeBridge(t, "cat "+shellprefix.Literal(toolCall)+"\ntouch \"$CLAUDE_STANDIN_READY\"\nexec sleep 86400\n", stdout, productBoundsEnv)
	p.awaitFull("the bridge's stdout full, the shim reading none of it", shim)
	state, left := p.hangUp()
	if code := state.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("the bridge ended %v, want exit %d, Claude Code's status once SIGTERM ended it:\n%s",
			state, 128+int(syscall.SIGTERM), p.logged())
	}
	if !strings.Contains(p.logged(), "leaving them") {
		t.Errorf("the bridge did not say it leaves the frames the shim has not read:\n%s", p.logged())
	}
	if len(left) > 0 {
		t.Errorf("the bridge left %q in TMPDIR", left)
	}
}

// The shim stops reading, as it does while its write to the daemon waits, for longer than the
// bridge holds frames, and Claude Code writes on: the bridge stops taking Claude Code's output, so
// Claude Code waits on its own stdout and is never signalled, and once the shim reads again every
// frame arrives, in order, and the session ends as Claude Code ends it.
func TestClaudeBridgeHoldsClaudeCodeWhileTheShimPauses(t *testing.T) {
	t.Parallel()
	const frames = 2000
	dir := t.TempDir()
	stream, signals := filepath.Join(dir, "frames"), filepath.Join(dir, "signals")
	var lines strings.Builder
	pad := strings.Repeat("x", 4000)
	for i := range frames {
		fmt.Fprintf(&lines, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t%d","name":"Bash","input":{"i":%d,"pad":"%s"}}]}}`+"\n", i, i, pad)
	}
	if err := os.WriteFile(stream, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	shim, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer shim.Close()
	p := startClaudeBridge(t, "trap "+shellprefix.Literal("echo TERM >>"+shellprefix.Literal(signals))+" TERM\n"+
		"trap "+shellprefix.Literal("echo HUP >>"+shellprefix.Literal(signals))+" HUP\n"+
		"touch \"$CLAUDE_STANDIN_READY\"\ncat "+shellprefix.Literal(stream)+"\n", stdout)
	p.await("the bridge holding Claude Code's output for the shim", func() bool {
		return strings.Contains(p.logged(), "Claude Code's output waits")
	})
	claudeOut, err := os.OpenFile(fmt.Sprintf("/proc/%d/fd/1", p.claudePID()), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open Claude Code's stdout: %v", err)
	}
	p.awaitFull("Claude Code's stdout full, the bridge taking none of it", claudeOut)
	_ = claudeOut.Close()

	next, reader := 0, bufio.NewReader(shim)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			break
		}
		var frame struct {
			Type string `json:"type"`
			Args struct {
				I int `json:"i"`
			} `json:"args"`
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatalf("frame %d is not whole: %v", next, err)
		}
		if frame.Type == "tool_execution_start" {
			if frame.Args.I != next {
				t.Fatalf("frame %d is tool call %d, want them in order", next, frame.Args.I)
			}
			next++
		}
	}
	state, left := p.exit("Claude Code's exit")
	if next != frames {
		t.Errorf("the shim read %d of the %d tool-call frames", next, frames)
	}
	if code := state.ExitCode(); code != 0 {
		t.Errorf("the bridge ended %v, want exit 0, Claude Code's:\n%s", state, p.logged())
	}
	if got, err := os.ReadFile(signals); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Claude Code was signalled: %q (%v)\n%s", got, err, p.logged())
	}
	if len(left) > 0 {
		t.Errorf("the bridge left %q in TMPDIR", left)
	}
}

func (p *claudeBridgeProcess) blockOnAPrompt() {
	p.t.Helper()
	p.send(shimwire.Prompt{ID: "p1", DeliveryID: "d-p1", Message: strings.Repeat("x", 256<<10)})
	stdin, err := os.OpenFile(fmt.Sprintf("/proc/%d/fd/0", p.claudePID()), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		p.t.Fatalf("open Claude Code's stdin: %v", err)
	}
	defer stdin.Close()
	p.awaitFull("Claude Code's stdin full, Claude Code reading none of it", stdin)
}

var startedPID = regexp.MustCompile(`\(pid (\d+)\)`)

func (p *claudeBridgeProcess) claudePID() int {
	p.t.Helper()
	p.await("the bridge logging Claude Code's pid", func() bool { return startedPID.MatchString(p.logged()) })
	match := startedPID.FindStringSubmatch(p.logged())
	pid, err := strconv.Atoi(match[1])
	if err != nil {
		p.t.Fatal(err)
	}
	return pid
}

func (p *claudeBridgeProcess) awaitFull(what string, pipe *os.File) {
	p.t.Helper()
	fd := int(pipe.Fd())
	size, err := unix.FcntlInt(uintptr(fd), unix.F_GETPIPE_SZ, 0)
	if err != nil {
		p.t.Fatalf("the pipe's size: %v", err)
	}
	p.await(what, func() bool {
		held, err := unix.IoctlGetInt(fd, unix.TIOCINQ)
		return err == nil && held > size-os.Getpagesize()
	})
}
