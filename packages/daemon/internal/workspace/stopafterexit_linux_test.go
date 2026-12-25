package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

func TestACommandThatExitedBeforeItsBudgetEndedIsNotTimedOutWhenItsReapComesAfter(t *testing.T) {
	t.Parallel()

	t.Run("Run", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fakeGit := filepath.Join(dir, "git")
		if err := execfile.Write(fakeGit, []byte("#!/bin/sh\necho 'fatal: unable to access' >&2\nexit 128\n"), 0o700); err != nil {
			t.Fatalf("write the fake git: %v", err)
		}
		budget, timeout := time.Second, testwait.Remaining(t)
		ran := runReapedPastBudget(t, budget, "Run", func(ctx context.Context, start procgroup.Starter, graceNow func() time.Time) runAnswer {
			run := NewRunner(start, timeout, map[string]string{"git": fakeGit}).(execRunner)
			run.graceNow = graceNow
			result, err := run.Run(ctx, Command{Dir: dir, Argv: []string{"git"}, Timeout: timeout})
			return runAnswer{result, err}
		})

		if ran.err != nil {
			t.Fatalf("Run = %v, want the git's own exit", ran.err)
		}
		if ran.result.TimedOut || ran.result.ExitCode != 128 {
			t.Errorf("Run = exit %d, TimedOut %t; want exit 128, not timed out: git failed on its own inside its %s budget, which ended before the runner reaped it", ran.result.ExitCode, ran.result.TimedOut, budget)
		}
	})

	t.Run("RunCommand", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		budget := time.Second
		ran := runReapedPastBudget(t, budget, "RunCommand", func(ctx context.Context, start procgroup.Starter, graceNow func() time.Time) commandAnswer {
			out, err := runCommandOn(ctx, start, graceNow, budget, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", "echo refused >&2; exit 3"})
			return commandAnswer{out, err}
		})

		if ran.err == nil || !strings.Contains(ran.err.Error(), "Command failed (exit 3)") || strings.Contains(ran.err.Error(), "timed out") {
			t.Errorf("RunCommand = %q, %v; want an error naming %q and no timeout: the command exited on its own inside its %s budget, which ended before the runner reaped it",
				ran.out, ran.err, "Command failed (exit 3)", budget)
		}
	})
}

func runReapedPastBudget[T any](t *testing.T, budget time.Duration, name string, run func(context.Context, procgroup.Starter, func() time.Time) T) T {
	t.Helper()
	fake, ctx := fakeBudget(t, budget)
	held, signalled := make(chan error, 1), make(chan struct{})
	var signalling sync.Once
	// The stop reads its grace clock right after its SIGTERM reached the group, and only then. The runner's Wait is
	// held until that read, so the stop peeks and signals while the command's own process is an exit awaiting its reap.
	graceNow := func() time.Time {
		signalling.Do(func() { close(signalled) })
		return time.Now()
	}
	testEnded := t.Context().Done()
	start := func(cmd *exec.Cmd) (func(), error) {
		done, err := procgroup.NoReaper(cmd)
		if err != nil {
			held <- err
			return done, err
		}
		held <- holdExit(cmd.Process.Pid)
		select {
		case <-signalled:
		case <-testEnded:
		}
		return done, nil
	}
	answered := inFlight(func() T { return run(ctx, start, graceNow) })

	if err := testwait.Receive(t, "the exit of the command's own process, its reap held", held); err != nil {
		t.Fatalf("hold the exit of the command's own process unreaped: %v", err)
	}
	fake.Advance(budget)
	return testwait.Receive(t, name+" once its reap came after its budget's end", answered)
}

func holdExit(pid int) error {
	var info unix.Siginfo
	for {
		if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
