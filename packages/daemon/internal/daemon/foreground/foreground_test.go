package foreground

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testkernel"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func startsIgnoring(t *testing.T, wrap func(string) string, sig string) bool {
	t.Helper()
	probe := `trap "echo caught" ` + sig + `; kill -s ` + sig + ` $$ || exit 3; echo sent`
	out, err := exec.CommandContext(testwait.Context(t), "sh", "-c", wrap("exec sh -c '"+probe+"'")).Output()
	if err != nil {
		t.Fatalf("a child shell's probe of its SIG%s: %v", sig, err)
	}
	switch string(out) {
	case "sent\n":
		return true
	case "caught\nsent\n":
		return false
	}
	t.Fatalf("a child shell's probe of its SIG%s printed %q, want %q or %q", sig, out, "sent\n", "caught\nsent\n")
	return false
}

func requireStartedAtDefault(t *testing.T, sig string) {
	t.Helper()
	ignored := startsIgnoring(t, bare, sig)
	found, verdict := "trapped it", "at its default, so the row runs"
	if ignored {
		found, verdict = "could not trap it", "ignored, so the row cannot run"
	}
	_, _ = fmt.Fprintf(os.Stderr, "signal probe: %s needs this test process started with SIG%s at its default; a child shell started bare %s, so SIG%s is %s\n", t.Name(), sig, found, sig, verdict)
	if !ignored {
		return
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("this test process was started with SIG%s ignored (a child shell started bare could not trap it); CI's runner starts go test with every signal at its default, so this runner, or startsIgnoring, is broken", sig)
	}
	t.Skipf("this test process was started with SIG%s ignored (a child shell started bare could not trap it), so the row cannot tell an ignore the attempt set from one it inherited", sig)
}

func ignoredBy(t *testing.T, wrap func(string) string) uint64 {
	t.Helper()
	out, err := exec.CommandContext(testwait.Context(t), "sh", "-c", wrap("exec sed -n 's/^SigIgn:[[:space:]]*//p' /proc/self/status")).Output()
	if err != nil {
		t.Fatalf("read a child's SigIgn: %v", err)
	}
	value := strings.TrimSpace(string(out))
	if value == "" {
		t.Fatal("a child's /proc/self/status has no SigIgn line, though this kernel's probe found one")
	}
	mask, err := strconv.ParseUint(value, 16, 64)
	if err != nil {
		t.Fatalf("parse SigIgn %q: %v", out, err)
	}
	return mask
}

func bit(sig syscall.Signal) uint64 { return 1 << (uint(sig) - 1) }

func bare(command string) string { return command }

func terminalAttempt(t *testing.T) (*terminalJob, *exec.Cmd) {
	t.Helper()
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { devNull.Close() })
	attempt := exec.Command("true")
	attempt.SysProcAttr = &syscall.SysProcAttr{}
	return &terminalJob{fd: int(devNull.Fd()), owner: syscall.Getpgrp()}, attempt
}

//nolint:paralleltest // it changes the whole process's SIGTTOU disposition (terminalJob.Attach, Release).
func TestATerminalAttemptLeavesLaterChildrenSIGTTOUsDefault(t *testing.T) {
	requireStartedAtDefault(t, "TTOU")
	job, attempt := terminalAttempt(t)
	job.Attach(attempt)
	during := startsIgnoring(t, bare, "TTOU")
	job.Release()
	if !during {
		t.Fatal("while the attempt holds the terminal, a child's shell can trap SIGTTOU: SIGTTOU is not ignored")
	}
	if startsIgnoring(t, bare, "TTOU") {
		t.Fatal("after release a child's shell starts with SIGTTOU ignored, as signal.Reset alone leaves it")
	}
	t.Run("a child's SigIgn after release is as before the attempt", func(t *testing.T) {
		testkernel.RequireSignalMasks(t, "SigIgn")
		before := ignoredBy(t, bare)
		job, attempt := terminalAttempt(t)
		job.Attach(attempt)
		during := ignoredBy(t, bare)
		job.Release()
		if during&bit(syscall.SIGTTOU) == 0 {
			t.Fatalf("while the attempt holds the terminal, SigIgn = %#x: SIGTTOU is not ignored", during)
		}
		if after := ignoredBy(t, bare); after != before {
			t.Fatalf("after release a child's SigIgn = %#x, want %#x as before the attempt", after, before)
		}
	})
}

func TestATerminalAttemptIgnoresSIGTSTP(t *testing.T) {
	t.Parallel()
	requireStartedAtDefault(t, "TSTP")
	job := &terminalJob{}
	if !startsIgnoring(t, job.Script, "TSTP") {
		t.Fatal("a terminal attempt's launch can trap SIGTSTP: SIGTSTP is not ignored")
	}
	if startsIgnoring(t, bare, "TSTP") {
		t.Fatal("this process's own SIGTSTP changed: a child's shell starts with it ignored")
	}
	t.Run("a terminal attempt's SigIgn holds SIGTSTP and this process's does not", func(t *testing.T) {
		testkernel.RequireSignalMasks(t, "SigIgn")
		if mask := ignoredBy(t, job.Script); mask&bit(syscall.SIGTSTP) == 0 {
			t.Fatalf("a terminal attempt's SigIgn = %#x: SIGTSTP is not ignored", mask)
		}
		if mask := ignoredBy(t, bare); mask&bit(syscall.SIGTSTP) != 0 {
			t.Fatalf("this process's own SIGTSTP changed: a child's SigIgn = %#x", mask)
		}
	})
}

func TestATerminalAttemptEndedByCtrlCIsInterrupted(t *testing.T) {
	t.Parallel()
	ended := func(script string) *os.ProcessState {
		t.Helper()
		cmd := exec.Command("sh", "-c", script)
		_ = cmd.Run()
		return cmd.ProcessState
	}
	job := &terminalJob{}
	for _, tc := range []struct {
		name   string
		script string
		want   bool
	}{
		{"died of SIGINT", "kill -INT $$", true},
		{"caught it and exited 130", "exit 130", true},
		{"exited 1", "exit 1", false},
		{"died of SIGTERM", "kill -TERM $$", false},
		{"exited 0", "exit 0", false},
	} {
		if got := job.Interrupted(ended(tc.script)); got != tc.want {
			t.Errorf("%s: interrupted = %v, want %v", tc.name, got, tc.want)
		}
	}
	var background *terminalJob
	if background.Interrupted(ended("exit 130")) {
		t.Error("an attempt away from a terminal that exited 130 counts as interrupted")
	}
}

func TestATerminalAttemptRecordsACtrlCTheLaunchExitsZeroOn(t *testing.T) {
	t.Parallel()
	job := &terminalJob{}
	run := func(ctrlC bool) *os.ProcessState {
		t.Helper()
		dir := t.TempDir()
		release, ready := filepath.Join(dir, "release"), filepath.Join(dir, "ready")
		launch := `exec sh -c 'trap "" INT; : > "$3"; while [ ! -e "$1" ] && kill -0 "$2" 2>/dev/null; do sleep 0.01; done; exit 0' sh ` +
			shellprefix.Literal(release) + " " + shellprefix.Literal(strconv.Itoa(os.Getpid())) + " " + shellprefix.Literal(ready)
		cmd := exec.Command("sh", "-c", job.Script(launch))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			_ = cmd.Wait()
		}()
		defer func() {
			select {
			case <-exited:
				return
			default:
			}
			if err := os.WriteFile(release, nil, 0o644); err != nil {
				t.Errorf("release the launch during cleanup: %v", err)
				if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Errorf("kill the unreleased launch's process group: %v", err)
				}
			}
			testwait.Receive(t, "the attempt's shell to exit after its cleanup", exited)
		}()
		if ctrlC {
			testwait.Until(t, "the launch to start under the attempt's INT trap (the reading is the stat of its ready file)", func() (string, bool) {
				_, err := os.Stat(ready)
				return fmt.Sprint(err), err == nil
			})
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the attempt's shell to exit after the release", exited)
		return cmd.ProcessState
	}
	if state := run(true); state.ExitCode() != 130 || !job.Interrupted(state) {
		t.Fatalf("a Ctrl-C the launch answered with exit 0: exit %d, interrupted %v; want 130 and interrupted", state.ExitCode(), job.Interrupted(state))
	}
	if state := run(false); state.ExitCode() != 0 || job.Interrupted(state) {
		t.Fatalf("no Ctrl-C: exit %d, interrupted %v; want the launch's 0 and not interrupted", state.ExitCode(), job.Interrupted(state))
	}
}

type chunks []string

func (c *chunks) Write(p []byte) (int, error) {
	*c = append(*c, string(p))
	return len(p), nil
}

func TestTheTerminalCopyDropsTheProbesReportAndShowsAPromptAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		writes []string
		want   []string
	}{
		{"a prompt with no newline", []string{"Enter PIN: "}, []string{"Enter PIN: "}},
		{"the report dropped whole, the rest kept", []string{"warn\nLEGION_PLUGIN_LOADED=yes\nLEGION_PLUGIN_LOADED_FROM=file:///x\ndone\n"}, []string{"warn\ndone\n"}},
		{"a marker split across writes", []string{"LEGION_PLU", "GIN_LOADED=no\n", "ok\n"}, []string{"ok\n"}},
		{"a line that only starts like one", []string{"LEGION_P", "ROFILE=x\n"}, []string{"LEGION_PROFILE=x\n"}},
		{"the report right after a prompt", []string{"Enter PIN: ", "LEGION_PLUGIN_LOADED=yes\nLEGION_PLUGIN_LOADED_FROM=file:///x\n"}, []string{"Enter PIN: "}},
		{"a false start inside a marker", []string{"LEGION_PLLEGION_PLUGIN_LOADED=no\nok\n"}, []string{"LEGION_PLok\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got chunks
			filter := &markerFilter{w: &got}
			for _, write := range tc.writes {
				if n, err := filter.Write([]byte(write)); n != len(write) || err != nil {
					t.Fatalf("Write(%q) = %d, %v; want %d, nil", write, n, err, len(write))
				}
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("the terminal got %q, want %q", got, tc.want)
			}
		})
	}
}
