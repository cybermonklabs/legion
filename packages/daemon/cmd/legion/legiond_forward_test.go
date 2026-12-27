package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func legionForForwardTest(t *testing.T) string {
	t.Helper()
	copy := copyLegionForForwardTest(t)
	if err := os.Symlink(buildLegion(t)+".deadline", copy+".deadline"); err != nil {
		t.Fatal(err)
	}
	return copy
}

func copyLegionForForwardTest(t *testing.T) string {
	t.Helper()
	binary := buildLegion(t)
	dir := t.TempDir()
	copy := filepath.Join(dir, "legion")
	if err := os.Link(binary, copy); err != nil {
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		if err := execfile.Write(copy, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return copy
}

func TestAdminForwardsBeforeSignalHandlers(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"controller", "start"}, {"controller", "prompt"}, {"probe-boot"}, {"merge-history-report"}} {
		if got := forwardAtStartup(args); got != strings.Join(args, " ") {
			t.Errorf("forwardAtStartup(%q) = %q", args, got)
		}
	}
	if got := forwardAtStartup([]string{"controller", "other"}); got != "" {
		t.Errorf("unknown controller command forwarded as %q", got)
	}
}

func TestEachForwardedCommandExecsLegiondWithItsOwnArguments(t *testing.T) {
	t.Parallel()
	binary := legionForForwardTest(t)
	dir := filepath.Dir(binary)
	argsFile := filepath.Join(dir, "args")
	daemon := filepath.Join(dir, "legiond")
	if err := execfile.Write(daemon, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FORWARD_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"start", "--config", "/a path/legion.yaml"},
		{"start", "--", "--check-config"},
		{"config", "check", "--config", "/another path/legion.yaml"},
		{"controller", "start", "--config", "/controller path/legion.yaml"},
		{"controller", "prompt", "--terminal"},
		{"probe-boot", "--config", "/probe path/legion.yaml"},
		{"merge-history-report", "--config", "/report path/legion.yaml", "--project", "TEST"},
	} {
		cmd := exec.Command(binary, args...)
		cmd.Env = append(os.Environ(), "FORWARD_ARGS="+argsFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("legion %v: %v\n%s", args, err, out)
		}
		data, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("legion %v did not execute legiond: %v", args, err)
		}
		got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if !slices.Equal(got, args) {
			t.Fatalf("legiond argv = %q, want %q", got, args)
		}
	}
	if err := os.Remove(argsFile); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--check-config", "-check-config=true"} {
		cmd := exec.Command(binary, "start", arg)
		cmd.Env = append(os.Environ(), "FORWARD_ARGS="+argsFile)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), `--check-config is now "legion config check"`) {
			t.Fatalf("legion start %s: %v, %q", arg, err, out)
		}
		if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
			t.Fatalf("legion start %s executed legiond: %v", arg, err)
		}
	}
}

func TestLegionStartWithoutLegiondNamesWhereItLooked(t *testing.T) {
	t.Parallel()
	binary := legionForForwardTest(t)
	cmd := exec.Command(binary, "start", "--config", filepath.Join(t.TempDir(), "missing.yaml"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(binary))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("start without legiond succeeded: %s", out)
	}
	if !strings.Contains(string(out), filepath.Join(filepath.Dir(binary), "legiond")) {
		t.Fatalf("refusal does not name the sibling: %s", out)
	}
	control := exec.Command(binary, "version")
	control.Env = cmd.Env
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("legion version without legiond: %v\n%s", err, out)
	}
}

func TestForwardedCommandsKeepLegionUsageErrors(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	for _, args := range [][]string{{"start", "broken.yaml"}, {"config", "check", "broken.yaml"}} {
		cmd := exec.Command(binary, args...)
		out, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		want := "legion " + strings.Join(args[:len(args)-1], " ") + `: unexpected argument "broken.yaml"; name the configuration with --config <file>`
		if !ok || exit.ExitCode() != 2 || !strings.Contains(string(out), want) {
			t.Fatalf("legion %q: %v, %q; want exit 2 and %q", args, err, out, want)
		}
	}
}

func TestCancelledForwardDoesNotExecLegiond(t *testing.T) {
	t.Parallel()
	if kind := os.Getenv("FORWARD_CANCEL_CHILD"); kind != "" {
		ctx, cancel := context.WithCancelCause(context.Background())
		want := error(context.Canceled)
		if kind == "term" {
			cancel(errors.New(syscall.SIGTERM.String() + " signal received"))
			want = clicmd.ExitCode(128 + int(syscall.SIGTERM))
		} else {
			cancel(context.Canceled)
		}
		root := newRoot(os.Stdout, os.Stderr, processWorkspace())
		root.SetArgs([]string{"start"})
		if err := root.ExecuteContext(ctx); err != want {
			os.Exit(2)
		}
		return
	}
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "test-binary")
	if err := os.Link(self, child); err != nil {
		src, err := os.Open(self)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = src.Close() }()
		if err := programfile.Write(child, os.O_EXCL, 0700, src); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(dir, "executed")
	if err := execfile.Write(filepath.Join(dir, "legiond"), []byte("#!/bin/sh\ntouch \"$FORWARD_MARKER\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"cancel", "term"} {
		cmd := exec.Command(child, "-test.run=^TestCancelledForwardDoesNotExecLegiond$")
		cmd.Env = append(os.Environ(), "FORWARD_CANCEL_CHILD="+kind, "FORWARD_MARKER="+marker)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s forward: %v\n%s", kind, err, out)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("%s forward executed legiond: %v", kind, err)
		}
	}
}

// A stop sent while the CLI is handing off must kill either the CLI or its daemon. The CLI
// fixture reads its bounds file in an init function, after every package's init and before main
// forwards, so a FIFO in that file's place holds the CLI on the near side of exec until the test
// writes the bounds. A FIFO at <binary>.exec holds it in main, right before the exec of legiond.
func TestForwardDoesNotLoseSIGTERMBeforeExec(t *testing.T) {
	t.Parallel()
	binary := copyLegionForForwardTest(t)
	bounds, err := os.ReadFile(buildLegion(t) + ".deadline")
	if err != nil {
		t.Fatal(err)
	}
	hold := binary + ".deadline"
	if err := syscall.Mkfifo(hold, 0600); err != nil {
		t.Fatal(err)
	}
	daemon := filepath.Join(filepath.Dir(binary), "legiond")
	script := "#!/bin/sh\ntrap 'exit 143' TERM\necho daemon-started\nwhile :; do :; done\n"
	if err := execfile.Write(daemon, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"start"}, {"config", "check"}} {
		held := startHeldForward(t, binary, hold, args)
		held.signal(t)
		if status, out := held.finish(t); !status.Signaled() || status.Signal() != syscall.SIGTERM || out != "" {
			t.Fatalf("%v held before exec: status %v, output %q; want killed by SIGTERM with no daemon", args, status, out)
		}
		handoff := binary + ".exec"
		if err := syscall.Mkfifo(handoff, 0600); err != nil {
			t.Fatal(err)
		}
		window := startHeldForward(t, binary, hold, args)
		window.release(t, bounds)
		window.hold = window.await(t, "the hand-off to legiond", handoff)
		window.signal(t)
		if status, out := window.finish(t); !status.Signaled() || status.Signal() != syscall.SIGTERM || out != "" {
			t.Fatalf("%v signalled at the hand-off to legiond: status %v, output %q; want killed by SIGTERM with no daemon", args, status, out)
		}
		if err := os.Remove(handoff); err != nil {
			t.Fatal(err)
		}
		for i := range 100 {
			trial := startHeldForward(t, binary, hold, args)
			trial.release(t, bounds)
			trial.signal(t)
			if status, out := trial.finish(t); status.ExitStatus() != 143 && (!status.Signaled() || status.Signal() != syscall.SIGTERM) {
				t.Fatalf("%v trial %d signalled as it was let go: status %v, output %q", args, i, status, out)
			}
		}
		started := startHeldForward(t, binary, hold, args)
		started.release(t, bounds)
		if line, err := started.out.ReadString('\n'); err != nil || line != "daemon-started\n" {
			t.Fatalf("%v: the daemon did not start: %q, %v", args, line, err)
		}
		started.signal(t)
		if status, out := started.finish(t); status.ExitStatus() != 143 {
			t.Fatalf("%v after the daemon started: status %v, output %q; want the daemon's exit 143", args, status, out)
		}
	}
	for _, handler := range []string{"notify", "ignore"} {
		refused := startHeldForward(t, binary, hold, []string{"start"}, "LEGION_TEST_FIXTURE_SIGTERM_HANDLER="+handler)
		refused.release(t, bounds)
		if line, _ := refused.out.ReadString('\n'); line != "" {
			t.Fatalf("the fixture let a CLI that took SIGTERM with os/signal (%s) hand off to legiond: %q", handler, line)
		}
		if status, _ := refused.finish(t); status.ExitStatus() != 2 || !strings.Contains(refused.stderr.String(), "before the hand-off to legiond") {
			t.Fatalf("a CLI that took SIGTERM with os/signal (%s): status %v, stderr %q; want the fixture's refusal", handler, status, refused.stderr.String())
		}
	}
}

type heldForward struct {
	args   []string
	cmd    *exec.Cmd
	ctx    context.Context
	cancel context.CancelFunc
	read   *os.File
	out    *bufio.Reader
	hold   *os.File
	exited chan struct{}
	err    error
	stderr strings.Builder
}

func startHeldForward(t *testing.T, binary, hold string, args []string, env ...string) *heldForward {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	read, write, err := os.Pipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	h := &heldForward{args: args, cmd: exec.CommandContext(ctx, binary, args...), ctx: ctx, cancel: cancel,
		read: read, out: bufio.NewReader(read), exited: make(chan struct{})}
	h.cmd.Env = append(os.Environ(), env...)
	h.cmd.Stdout, h.cmd.Stderr = write, &h.stderr
	err = h.cmd.Start()
	_ = write.Close()
	if err != nil {
		cancel()
		_ = read.Close()
		t.Fatal(err)
	}
	go func() { h.err = h.cmd.Wait(); close(h.exited) }()
	t.Cleanup(h.close)
	h.hold = h.await(t, "its bounds file", hold)
	return h
}

func (h *heldForward) await(t *testing.T, what, path string) *os.File {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("legion %v to open %s", h.args, what), func() (*os.File, bool) {
		select {
		case <-h.exited:
			t.Fatalf("legion %v exited before it opened %s: %v; stderr %q", h.args, what, h.err, h.stderr.String())
		default:
		}
		file, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		return file, err == nil
	})
}

func (h *heldForward) close() {
	h.cancel()
	<-h.exited
	_ = h.read.Close()
	if h.hold != nil {
		_ = h.hold.Close()
		h.hold = nil
	}
}

func (h *heldForward) release(t *testing.T, bounds []byte) {
	t.Helper()
	_, err := h.hold.Write(bounds)
	if closeErr := h.hold.Close(); err == nil {
		err = closeErr
	}
	h.hold = nil
	if err != nil {
		t.Fatalf("legion %v: write its bounds: %v", h.args, err)
	}
}

func (h *heldForward) signal(t *testing.T) {
	t.Helper()
	if err := h.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("legion %v: signal: %v", h.args, err)
	}
}

func (h *heldForward) finish(t *testing.T) (syscall.WaitStatus, string) {
	t.Helper()
	<-h.exited
	out, _ := io.ReadAll(h.out)
	lost := h.ctx.Err() != nil
	h.close()
	if lost {
		t.Fatalf("legion %v: SIGTERM was lost; output %q", h.args, out)
	}
	var exit *exec.ExitError
	if !errors.As(h.err, &exit) {
		t.Fatalf("legion %v: exit = %v; output %q", h.args, h.err, out)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("legion %v: no wait status in %v", h.args, h.err)
	}
	return status, string(out)
}
