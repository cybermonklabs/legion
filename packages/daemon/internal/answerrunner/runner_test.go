package answerrunner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheRelayReportsSIGKILLWhenTheMemoryWatchStopsAGroup(t *testing.T) {
	// Not parallel: Serve reaps children process-wide and Relay reads the process's working directory.
	socket := testtmp.Socket(t, "runner.sock")
	t.Chdir(t.TempDir())
	fixtures, _, _ := fakeMemoryWatch(t, "1000", "900", "0")
	ticks := make(chan time.Time, 1)
	ready := make(chan *memoryWatch, 1)
	type stop struct {
		pgid int
		sig  syscall.Signal
	}
	signaled := make(chan stop, 1)
	logs := startTestRunner(t, socket, func(w *memoryWatch) {
		w.proc, w.cgroupRoot = fixtures.proc, fixtures.cgroupRoot
		w.ticks = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
		w.kill = func(pgid int, sig syscall.Signal) error {
			signaled <- stop{pgid, sig}
			return syscall.Kill(pgid, sig)
		}
		ready <- w
	})
	watch := testwait.Receive(t, "memory-watch setup", ready)
	var stdout, stderr testlog.Buffer
	type result struct {
		code int
		err  error
	}
	finished := make(chan result, 1)
	go func() {
		code, err := Relay(testwait.Context(t), socket, []string{"/bin/sh", "-c", `echo "$$"; exec /bin/sleep 300`}, strings.NewReader(""), &stdout, &stderr)
		finished <- result{code, err}
	}()
	pid := testwait.Until(t, "relay receiving the command's PID", func() (int, bool) {
		text := stdout.String()
		id, err := strconv.Atoi(strings.TrimSpace(text))
		return id, err == nil && strings.HasSuffix(text, "\n") && id > 1
	})
	writeProcess(t, watch.proc, pid, pid, 80, "S")
	testwait.Eventually(t, "the runner tracking the command group", func() bool {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		return watch.groups[pid] != nil
	})
	ticks <- time.Time{}
	if got := testwait.Receive(t, "relay exit after the watch stops the group", finished); got.err != nil || got.code != 128+int(syscall.SIGKILL) {
		t.Fatalf("relay exit = %d, %v; want 137 (SIGKILL); stderr: %s", got.code, got.err, stderr.String())
	}
	if got := testwait.Receive(t, "signal sent to the command group", signaled); got != (stop{-pid, syscall.SIGKILL}) {
		t.Fatalf("watch signaled %v; want SIGKILL to group %d", got, pid)
	}
	line := fmt.Sprintf("memory watch: stopped group=%d rss_bytes=81920 use_bytes=900 limit_bytes=1000\n", pid)
	testwait.Eventually(t, "the runner logging the stopped group", func() bool {
		return strings.Contains(logs.String(), line)
	})
	if err := Probe(t.Context(), socket); err != nil {
		t.Fatalf("runner stopped serving after the kill: %v", err)
	}
}

func TestTheRunnerCreatesPrivateTMPDIRInTheWorkingDirectoryBeforeStart(t *testing.T) {
	// Not parallel: Serve reaps children process-wide and Relay reads the process's working directory.
	socket := testtmp.Socket(t, "runner.sock")
	// An answer's working directory is a direct engine/work/answer-* directory beside the socket.
	dir := filepath.Join(filepath.Dir(socket), "engine", "work", "answer-tmpdir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	startTestRunner(t, socket, WithMemoryWatch(false))
	t.Chdir(dir)
	t.Setenv("TMPDIR", "/discard-this-request-value")
	var stdout, stderr strings.Builder
	code, err := Relay(testwait.Context(t), socket, []string{"/bin/sh", "-c", `
		printf '%s\n' "$TMPDIR"
		[ -d "$TMPDIR" ] && /usr/bin/stat -c %a "$TMPDIR"
	`}, strings.NewReader(""), &stdout, &stderr)
	want := filepath.Join(dir, "tmp") + "\n700\n"
	if err != nil || code != 0 || stdout.String() != want {
		t.Fatalf("command exit = %d, %v; stdout = %q, want %q; stderr: %s", code, err, stdout.String(), want, stderr.String())
	}
}

func TestTheRunnerRemovesAnAnswerWorkingDirectoryAfterTheWholeGroupEnds(t *testing.T) {
	// Not parallel: Serve reaps children process-wide and Relay reads the process's working directory.
	socket := testtmp.Socket(t, "runner.sock")
	dir := filepath.Join(filepath.Dir(socket), "engine", "work", "answer-finished")
	marker := filepath.Join(t.TempDir(), "term")
	program := filepath.Join(filepath.Dir(marker), "answer")
	if err := testexec.WriteFile(program, []byte(`#!/bin/sh
		/bin/sh -c '
			trap '\''if [ -d "$TMPDIR" ]; then echo present > "$1"; fi; exit 0'\'' TERM
			: > "$TMPDIR/child-ready"
			/bin/sleep 300
		' child "$1" </dev/null >/dev/null 2>&1 &
		while [ ! -f "$TMPDIR/child-ready" ]; do /bin/sleep .01; done
		exit 29
	`), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Dir(marker)
	if err := os.Symlink(target, filepath.Join(dir, "outside-link")); err != nil {
		t.Fatal(err)
	}
	logs := startTestRunner(t, socket, WithMemoryWatch(false))
	t.Chdir(dir)
	var stderr strings.Builder
	code, err := Relay(testwait.Context(t), socket, []string{program, marker}, strings.NewReader(""), io.Discard, &stderr)
	if err != nil || code != 29 {
		t.Fatalf("command exit = %d, %v; want 29; stderr: %s", code, err, stderr.String())
	}
	if body, err := os.ReadFile(marker); err != nil || string(body) != "present\n" {
		t.Fatalf("child's TERM marker = %q, %v; want it to see its TMPDIR before it exits; runner log: %s", body, err, logs.String())
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("working directory after relay exit: %v; want it removed; runner log: %s", err, logs.String())
	}
}

func TestTheRunnerLeavesWorkingDirectoriesOutsideDirectAnswerDirectories(t *testing.T) {
	// Not parallel: Serve reaps children process-wide and Relay reads the process's working directory.
	socket := testtmp.Socket(t, "runner.sock")
	startTestRunner(t, socket, WithMemoryWatch(false))
	work := filepath.Join(filepath.Dir(socket), "engine", "work")
	for _, row := range []struct{ name, path string }{
		{"outside", filepath.Join(filepath.Dir(socket), "engine", "work-other", "answer-outside")},
		{"nested", filepath.Join(work, "nested", "answer-nested")},
		{"not an answer", filepath.Join(work, "unrelated")},
		{"symbolic link", filepath.Join(work, "answer-link")},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Not parallel: t.Chdir changes the process working directory used by Relay.
			dir := row.path
			if row.name == "symbolic link" {
				if err := os.MkdirAll(work, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), dir); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)
			var stderr strings.Builder
			// The command prints the TMPDIR it got, so a directory the runner does not own keeps
			// the request's environment and gains no tmp/ of the runner's.
			t.Setenv("TMPDIR", "/request-tmpdir")
			var stdout strings.Builder
			code, err := Relay(testwait.Context(t), socket, []string{"/bin/sh", "-c", `printf '%s\n' "$TMPDIR"`}, strings.NewReader(""), &stdout, &stderr)
			if err != nil || code != 0 {
				t.Fatalf("command exit = %d, %v; stderr: %s", code, err, stderr.String())
			}
			if got := stdout.String(); got != "/request-tmpdir\n" {
				t.Errorf("TMPDIR of a command outside an answer directory = %q; want the request's /request-tmpdir", got)
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("working directory outside the answer directories did not survive: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "tmp")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the runner made %s for a command outside an answer directory (Lstat: %v); want none", filepath.Join(dir, "tmp"), err)
			}
		})
	}
}

// startTestRunner serves the real Unix socket. Its cleanup waits for the runner and its reaper.
func startTestRunner(t *testing.T, socket string, options ...Option) *testlog.Buffer {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	logs := new(testlog.Buffer)
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, socket, func(format string, args ...any) { fmt.Fprintf(logs, format+"\n", args...) }, options...)
	}()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "answer runner shutdown", done); err != nil {
			t.Errorf("answer runner shutdown: %v\n%s", err, logs.String())
		}
	})
	testwait.Eventually(t, "answer runner readiness", func() bool {
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return Probe(attempt, socket) == nil
	})
	return logs
}
