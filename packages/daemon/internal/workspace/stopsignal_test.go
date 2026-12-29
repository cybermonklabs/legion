package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func inFlight[T any](f func() T) <-chan T {
	answered := make(chan T, 1)
	go func() { answered <- f() }()
	return answered
}

type commandAnswer struct {
	out string
	err error
}

type runAnswer struct {
	result Result
	err    error
}

func fakeBudget(t *testing.T, span time.Duration) (*clocktest.Fake, context.Context) {
	fake := clocktest.New(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	ctx, cancel := fake.WithTimeout(context.Background(), span)
	t.Cleanup(cancel)
	return fake, ctx
}

func awaitRunning[T any](t *testing.T, what string, running func() bool, answered <-chan T) {
	t.Helper()
	testwait.Eventually(t, what+", or the run's answer", func() bool { return running() || len(answered) > 0 })
	if !running() {
		t.Fatalf("the run answered %+v before %s, so this run proves nothing about its stop", <-answered, what)
	}
}

func fileExists(path string) func() bool {
	return func() bool {
		_, err := os.Stat(path)
		return err == nil
	}
}

const commandLives = `read -r hold <&3`

func TestRunCommandStopsItsCommandTheSameWay(t *testing.T) {
	t.Parallel()
	environment := []string{"PATH=" + os.Getenv("PATH")}

	t.Run("a command that handles SIGTERM removes its lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lock, ready := filepath.Join(dir, "index.lock"), filepath.Join(dir, "ready")
		budget := time.Second
		fake, ctx := fakeBudget(t, budget)
		start := withLifeline(newPipeLifeline(t), procgroup.NoReaper)
		script := `: >"$1"; trap 'rm -f "$1"; exit 0' TERM; : >"$2"; ` + commandLives

		answered := inFlight(func() commandAnswer {
			out, err := runCommandOn(ctx, start, fake.Now, budget, time.Now(), environment, dir, nil, []string{"sh", "-c", script, "sh", lock, ready})
			return commandAnswer{out, err}
		})
		awaitRunning(t, "the command's report that it runs ("+ready+")", fileExists(ready), answered)
		fake.Advance(budget)
		err := testwait.Receive(t, "RunCommand once its budget ended", answered).err

		if _, statErr := os.Stat(lock); !os.IsNotExist(statErr) {
			t.Errorf("the lock the command held is still there (%v) once its budget ended: the budget's end gave it no SIGTERM to remove it on (RunCommand = %v)", statErr, err)
		}
		if err == nil || !strings.HasPrefix(err.Error(), "Command timed out after 1 s") {
			t.Errorf("RunCommand = %v once its budget ended, want \"Command timed out after 1 s …\": the budget ended the command, however cleanly it then left", err)
		}
	})

	t.Run("a helper the command forked is stopped with it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		ready, marker := filepath.Join(dir, "ready"), filepath.Join(dir, "deaf-helper-of-this-row")
		trapped := filepath.Join(dir, "helper-trapped")
		budget := time.Second
		fake, ctx := fakeBudget(t, budget)
		if err := syscall.Mkfifo(trapped, 0o600); err != nil {
			t.Fatal(err)
		}
		start := withLifeline(newPipeLifeline(t), procgroup.NoReaper)
		helper := `trap '' TERM; printf 'ready\n' >"$2"; read -r hold <&3`
		script := `sh -c "$2" sh "$3" "$4" & trap '' TERM; read -r ready <"$4" || exit 2; : >"$1"; ` + commandLives

		began := make(chan struct{})
		var beginning sync.Once
		graceNow := func() time.Time {
			now := fake.Now()
			beginning.Do(func() { close(began) })
			return now
		}
		started := time.Now()
		answered := inFlight(func() commandAnswer {
			out, err := runCommandOn(ctx, start, graceNow, budget, started, environment, dir, nil, []string{"sh", "-c", script, "sh", ready, helper, marker, trapped})
			return commandAnswer{out, err}
		})
		awaitRunning(t, "the command's report that it runs ("+ready+")", fileExists(ready), answered)
		fake.Advance(budget)
		testwait.Receive(t, "the stop's grace to begin once the budget ended", began)
		fake.Advance(procgroup.StopGrace)
		err := testwait.Receive(t, "RunCommand once its grace ended", answered).err
		elapsed := time.Since(started)

		testwait.Until(t, fmt.Sprintf("the helper the command forked to be gone once the run ended in %s (RunCommand = %v)", elapsed, err), func() ([]string, bool) {
			left := gitProcessesUnder(t, marker)
			return left, len(left) == 0
		})
	})

	t.Run("execRunner reports a command that handled SIGTERM and exited 0 as timed out", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lock, ready := filepath.Join(dir, "index.lock"), filepath.Join(dir, "ready")
		fakeGit := filepath.Join(dir, "git")
		script := "#!/bin/sh\n: >\"" + lock + "\"\ntrap " + shellprefix.Literal("rm -f \""+lock+"\"; exit 0") + " TERM\n: >\"" + ready + "\"\n" + commandLives + "\n"
		if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
			t.Fatalf("write the fake git: %v", err)
		}
		budget, timeout := time.Second, testwait.Remaining(t)
		fake, ctx := fakeBudget(t, budget)
		start := withLifeline(newPipeLifeline(t), procgroup.NoReaper)
		run := NewRunner(start, timeout, map[string]string{"git": fakeGit}).(execRunner)
		run.graceNow = fake.Now

		started := time.Now()
		answered := inFlight(func() runAnswer {
			result, err := run.Run(ctx, Command{Dir: dir, Argv: []string{"git"}, Timeout: timeout})
			return runAnswer{result, err}
		})
		awaitRunning(t, "the git's report that it runs ("+ready+")", fileExists(ready), answered)
		fake.Advance(budget)
		ran := testwait.Receive(t, "the git's run once its budget ended", answered)
		result, err := ran.result, ran.err
		elapsed := time.Since(started)

		if err != nil {
			t.Fatalf("Run = %v after %s, want no error: the git exited 0 on its budget's SIGTERM, which is a timeout and not a failure to run", err, elapsed)
		}
		if !result.TimedOut || result.ExitCode != 0 {
			t.Errorf("Run = exit %d, TimedOut %t after %s; want exit 0 and timed out: the budget's end stopped a git that handled its SIGTERM and left", result.ExitCode, result.TimedOut, elapsed)
		}
		if _, statErr := os.Stat(lock); !os.IsNotExist(statErr) {
			t.Errorf("the lock the git held is still there (%v) after %s: the budget's end gave it no SIGTERM to remove it on", statErr, elapsed)
		}
	})
}
