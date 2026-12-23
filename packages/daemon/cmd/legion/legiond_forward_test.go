package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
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
)

func legionForForwardTest(t *testing.T) string {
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
	// The prebuilt CLI reads its deadline beside its executable, even with a stand-in daemon.
	if err := os.Symlink(binary+".deadline", copy+".deadline"); err != nil {
		t.Fatal(err)
	}
	return copy
}

func TestAdminForwardsBeforeSignalHandlers(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"controller", "start"}, {"probe-boot"}, {"merge-history-report"}} {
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

// A stop sent while the CLI is handing off must kill either the CLI or its daemon.
func TestForwardDoesNotLoseSIGTERMBeforeExec(t *testing.T) {
	t.Parallel()
	binary := legionForForwardTest(t)
	daemon := filepath.Join(filepath.Dir(binary), "legiond")
	script := "#!/bin/sh\ntrap 'exit 143' TERM\necho daemon-started\nwhile :; do :; done\n"
	if err := execfile.Write(daemon, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"start"}, {"config", "check"}} {
		// Cover the startup window of this machine, rather than assuming the Go binary starts
		// equally quickly on a workstation and in the build pool.
		calCtx, calCancel := context.WithTimeout(context.Background(), 10*time.Second)
		cal := exec.CommandContext(calCtx, binary, args...)
		stdout, err := cal.StdoutPipe()
		if err != nil {
			calCancel()
			t.Fatal(err)
		}
		cal.Stderr = io.Discard
		began := time.Now()
		if err := cal.Start(); err != nil {
			calCancel()
			t.Fatal(err)
		}
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil || line != "daemon-started\n" {
			_ = cal.Process.Kill()
			_ = cal.Wait()
			calCancel()
			t.Fatalf("%v: cannot calibrate signal probe: %q, %v", args, line, err)
		}
		window := max(90*time.Millisecond, 2*time.Since(began))
		_ = cal.Process.Signal(syscall.SIGTERM)
		_ = cal.Wait()
		calCancel()
		if window > time.Second {
			t.Fatalf("%v: signal probe cannot cover a %s startup window", args, window)
		}
		started, before := 0, 0
		for i := range 466 {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			cmd := exec.CommandContext(ctx, binary, args...)
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = io.Discard
			if err := cmd.Start(); err != nil {
				cancel()
				t.Fatal(err)
			}
			delay := time.Duration(i%91) * window / 90
			time.Sleep(delay)
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				_ = cmd.Wait()
				cancel()
				t.Fatalf("%v trial %d: signal: %v", args, i, err)
			}
			err := cmd.Wait()
			timedOut := ctx.Err() != nil
			cancel()
			if timedOut {
				t.Fatalf("%v trial %d at %s: SIGTERM was lost; output %q", args, i, delay, out.String())
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("%v trial %d at %s: exit = %v; output %q", args, i, delay, err, out.String())
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || exit.ExitCode() != 143 && (!status.Signaled() || status.Signal() != syscall.SIGTERM) {
				t.Fatalf("%v trial %d at %s: unexpected status %v", args, i, delay, err)
			}
			if bytes.Contains(out.Bytes(), []byte("daemon-started\n")) {
				started++
			} else {
				before++
			}
		}
		if started == 0 || before == 0 {
			t.Fatalf("%v: signal probe did not see both sides of exec (daemon started %d, not started %d)", args, started, before)
		}
	}
}
