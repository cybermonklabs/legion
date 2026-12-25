package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		ran := runReapedPastBudget(t, budget, "Run", func(ctx context.Context, start procgroup.Starter) runAnswer {
			run := NewRunner(start, timeout, map[string]string{"git": fakeGit})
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
		ran := runReapedPastBudget(t, budget, "RunCommand", func(ctx context.Context, start procgroup.Starter) commandAnswer {
			out, err := RunCommand(ctx, start, budget, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", "echo refused >&2; exit 3"})
			return commandAnswer{out, err}
		})

		if ran.err == nil || !strings.Contains(ran.err.Error(), "Command failed (exit 3)") || strings.Contains(ran.err.Error(), "timed out") {
			t.Errorf("RunCommand = %q, %v; want an error naming %q and no timeout: the command exited on its own inside its %s budget, which ended before the runner reaped it",
				ran.out, ran.err, "Command failed (exit 3)", budget)
		}
	})
}

func runReapedPastBudget[T any](t *testing.T, budget time.Duration, name string, run func(context.Context, procgroup.Starter) T) T {
	t.Helper()
	fake, deadline := fakeBudget(t, budget)
	ctx := &derivedBudget{Context: deadline}
	held, entered := make(chan error, 1), make(chan struct{})
	var unreapedAtStop bool
	var peekErr error
	testEnded := t.Context().Done()
	start := func(cmd *exec.Cmd) (func(), error) {
		stop := cmd.Cancel
		cmd.Cancel = func() error {
			unreapedAtStop, peekErr = exitedUnreaped(cmd.Process.Pid)
			close(entered)
			return stop()
		}
		done, err := procgroup.NoReaper(cmd)
		if err != nil {
			held <- err
			return done, err
		}
		held <- holdExit(cmd.Process.Pid)
		select {
		case <-entered:
		case <-testEnded:
		}
		return done, nil
	}
	answered := inFlight(func() T { return run(ctx, start) })

	if err := testwait.Receive(t, "the exit of the command's own process, its reap held", held); err != nil {
		t.Fatalf("hold the exit of the command's own process unreaped: %v", err)
	}
	fake.Advance(budget)
	awaitRunning(t, "the stop its budget's end began", closed(entered), answered)
	ran := testwait.Receive(t, name+" once its reap came after its budget's end", answered)
	if !unreapedAtStop {
		t.Fatalf("the stop began with the command's own process not an exit awaiting its reap (waitid: %v): the order this run forces did not happen, so it proves nothing", peekErr)
	}
	return ran
}

func holdExit(pid int) error {
	var info unix.Siginfo
	for {
		if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func exitedUnreaped(pid int) (bool, error) {
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
	return err == nil && info.Signo == int32(unix.SIGCHLD), err
}

func closed(ch <-chan struct{}) func() bool {
	return func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
}
