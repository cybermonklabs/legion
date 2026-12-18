package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// procgroup.Err is execRunner's one classification of a command's error: nil for an ordinary exit
// or for exec.ErrWaitDelay (a clean exit whose I/O draining outlived WaitDelay), either way read
// from cmd.ProcessState.ExitCode(). A fake git that exits 0 while a backgrounded child keeps its
// stdout pipe open proves that wiring end to end: RunChecked must succeed with ExitCode 0, not
// report the command's own clean exit as a failure.
func TestRunCheckedSucceedsWhenACommandExitsZeroWithAChildStillHoldingItsOutputOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "sleep.pid")
	fakeGit := filepath.Join(dir, "git")
	script := "#!/bin/sh\necho done\nsleep 3 & echo $! >" + shellprefix.Literal(pidFile) + "\nexit 0\n"
	if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake git: %v", err)
	}
	t.Cleanup(func() { killPIDFile(t, pidFile) })

	run := NewRunner(procgroup.NoReaper, 5*time.Second, map[string]string{"git": fakeGit})

	result, err := RunChecked(context.Background(), run, []string{"git"}, nil, dir)
	if err != nil {
		t.Fatalf("RunChecked = %v, want no error: the command exited 0 on its own", err)
	}
	if result.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", result.ExitCode)
	}
}

// A command that exits on its own inside its budget did not time out.
// runHeldPastBudget ends the fake budget after awaitReaped sees the git's own process gone,
// while a setsid child still holds the pipe outside the git's process group.
// Ending the budget cannot stop that child. Only the lifeline's release lets the pipe go.
// Reading TimedOut from the deadline having passed would report this git's own exit 128 as a
// timeout, which transientCloneFailure never retries. The command's Timeout and its WaitDelay
// (waitingPast) use testwait.Remaining as hang guards, so neither ends the run before the release.
func TestRunReportsTheCommandsOwnFailureNotATimeoutWhenAChildHoldsItsOutputPastTheDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "command.pid")
	fakeGit := filepath.Join(dir, "git")
	script := "#!/bin/sh\necho $$ >" + shellprefix.Literal(pidFile) + "\necho 'fatal: unable to access' >&2\nsetsid sh -c '" + testexec.PipeHolder + "' sh " + shellprefix.Literal(dir) + " &\nexit 128\n"
	if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake git: %v", err)
	}
	budget, timeout := time.Second, testwait.Remaining(t)
	ran := runHeldPastBudget(t, dir, budget, timeout, "Run", "the git's pipe", func(ctx context.Context, start procgroup.Starter) runAnswer {
		run := NewRunner(start, timeout, map[string]string{"git": fakeGit})
		result, err := run.Run(ctx, Command{Dir: dir, Argv: []string{"git"}, Timeout: timeout})
		return runAnswer{result, err}
	})

	if ran.err != nil {
		t.Fatalf("Run = %v, want the command's own exit", ran.err)
	}
	if ran.result.TimedOut || ran.result.ExitCode != 128 {
		t.Errorf("Run = exit %d, TimedOut %t; want exit 128, not timed out: git failed on its own inside its %s budget, which ended while its child still held the pipe", ran.result.ExitCode, ran.result.TimedOut, budget)
	}
}

// A command its caller's context ended was not cut off by its own Timeout: TimedOut is the
// Timeout's kill alone, and the run's error is the signal the stop sent (procgroup.Err), since the
// command has no exit of its own. A Run that read a timeout from the kill alone would call a clone
// its caller stopped a timeout, which transientCloneFailure never retries.
func TestRunDoesNotReportACommandItsCallerStoppedAsTimedOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	fakeGit := filepath.Join(dir, "git")
	script := "#!/bin/sh\n: >" + shellprefix.Literal(started) + "\nexec sleep 30\n"
	if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake git: %v", err)
	}
	run := NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": fakeGit})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cancelOnceExists(ctx, cancel, started)

	result, err := run.Run(ctx, Command{Dir: dir, Argv: []string{"git"}, Timeout: time.Minute})

	if err == nil || err.Error() != "signal: terminated" {
		t.Fatalf("Run = %v, want the signal that ended the killed command (signal: terminated): it has no exit of its own", err)
	}
	if result.TimedOut {
		t.Errorf("Run = exit %d, TimedOut true; want not timed out: the caller's context ended the command inside its minute", result.ExitCode)
	}
}

// A RunCommand command that exits on its own did not time out, however long a child still holding
// its output pipes then holds the run open: its exit is its answer. In the first case,
// runHeldPastBudget ends the fake budget after awaitReaped sees the command's own process gone.
// Its setsid child still holds the pipes. The helper releases that child after the budget ends,
// and waitingPast puts WaitDelay past the hold. Reading a timeout from the deadline having passed
// would report jj's own exit 3 as a timeout. In the second case, the context has no deadline.
// Its child holds the pipes until procgroup.WaitDelay gives up on them.
// A run that took exec.ErrWaitDelay for a failure would report that success as an error.
func TestRunCommandReportsTheCommandsOwnExitWhenAChildHoldsItsPipesPastIt(t *testing.T) {
	t.Parallel()
	budget := time.Second
	t.Run("an exit 3, the pipes held past the budget", func(t *testing.T) {
		dir := t.TempDir()
		script := `echo $$ >"$1/command.pid"; echo answered; echo refused >&2; setsid sh -c '` + testexec.PipeHolder + `' sh "$1" & exit 3`
		ran := runHeldPastBudget(t, dir, budget, testwait.Remaining(t), "RunCommand", "the command's pipes", func(ctx context.Context, start procgroup.Starter) commandAnswer {
			out, err := RunCommand(ctx, start, budget, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", script, "sh", dir})
			return commandAnswer{out, err}
		})

		if ran.err == nil || !strings.Contains(ran.err.Error(), "Command failed (exit 3)") || strings.Contains(ran.err.Error(), "timed out") {
			t.Errorf("RunCommand = %q, %v; want an error naming %q and no timeout: the command exited on its own inside its %s budget, which ended while its child still held the pipes",
				ran.out, ran.err, "Command failed (exit 3)", budget)
		}
	})

	t.Run("an exit 0 inside the budget", func(t *testing.T) {
		dir := t.TempDir()
		hold, err := testexec.NewPipeLifeline()
		if err != nil {
			t.Fatalf("make the lifeline for the child holding the command's pipes: %v", err)
		}
		t.Cleanup(func() { _ = hold.Release() })
		script := `echo answered; echo refused >&2; setsid sh -c '` + testexec.PipeHolder + `' sh "$1" & exit 0`
		started := time.Now()
		answered := inFlight(func() commandAnswer {
			out, err := RunCommand(context.Background(), withLifeline(hold, procgroup.NoReaper), budget, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", script, "sh", dir})
			return commandAnswer{out, err}
		})
		ran := testwait.Receive(t, "RunCommand once procgroup.WaitDelay gave up on the held pipes", answered)
		elapsed := time.Since(started)
		// The child took the pipes when the command forked it, before the command's exit, so a
		// mark it writes after the answer still shows that it held them.
		mark := testexec.PipeHolderMark(dir)
		testwait.Eventually(t, "the mark of the child holding the command's pipes ("+mark+")", holderMarked(t, mark))

		if elapsed < procgroup.WaitDelay {
			t.Fatalf("the run returned after %s, inside procgroup.WaitDelay: nothing held the pipe, so this run proves nothing", elapsed)
		}
		if ran.err != nil || ran.out != "answered" {
			t.Errorf("RunCommand = %q, %v after %s; want \"answered\" and no error: the command exited 0 on its own", ran.out, ran.err, elapsed)
		}
	})
}

// The commands of one save, one restore, or one adoption share a single budget, so a command can
// find it already spent before it starts: that is the budget running out, reported as a timeout,
// never a failure to run.
func TestRunCommandReportsABudgetSpentBeforeItStartedAsATimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := RunCommand(ctx, procgroup.NoReaper, time.Second, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, t.TempDir(), nil, []string{"sh", "-c", "exit 0"})

	if err == nil || !strings.HasPrefix(err.Error(), "Command timed out after 1 s") {
		t.Errorf("RunCommand under a spent budget = %v, want \"Command timed out after 1 s …\"", err)
	}
}

// A command RunCommand's caller stopped was not cut off by the budget: the restore runs under the
// launcher's own context (internal/launcher), so a launcher stopped mid-restore must read the
// signal its stop sent the command (procgroup.Err), never a timeout naming a budget that had not
// run out. The cancel lands once the command runs, never on one not yet started.
func TestRunCommandDoesNotReportACommandItsCallerStoppedAsATimeout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cancelOnceExists(ctx, cancel, marker)

	_, err := RunCommand(ctx, procgroup.NoReaper, time.Minute, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", `: >"$1"; exec sleep 30`, "sh", marker})

	if err == nil || strings.Contains(err.Error(), "timed out") || !strings.HasSuffix(err.Error(), ": signal: terminated") {
		t.Errorf("RunCommand = %v, want \"run …: signal: terminated\": the caller's context ended the command inside its minute", err)
	}
}

// A git or jj a signal ended after it said why it was failing (the memory guard's kill, another
// drain's SIGTERM) keeps that report: RunCommand's error names the signal and carries the stderr
// and the stale-lock note, as a failed exit's does, and so does a checked run's (runFailure). The
// runner's own error does not carry it: a transfer scrubs its token from the Result's stderr
// before checkedResult reads it (TestFetchScrubsTheTokenFromATransferASignalEnded). Without the
// report, the save's and the restore's notices would say only `signal: killed`.
func TestACommandASignalEndedKeepsItsReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	lock := filepath.Join(dir, "index.lock")
	if err := os.WriteFile(lock, []byte("held"), 0o600); err != nil {
		t.Fatal(err)
	}
	said := "fatal: Unable to create '" + lock + "': File exists."
	script := "echo \"fatal: Unable to create '$1': File exists.\" >&2; kill -KILL $$"
	t.Run("RunCommand", func(t *testing.T) {
		_, err := RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", script, "sh", lock})
		if err == nil || !strings.Contains(err.Error(), ": signal: killed\n"+said+"\ngit lock "+lock+" was last written ") {
			t.Errorf("RunCommand = %v, want the signal, then what the command said, then the stale-lock note", err)
		}
	})
	t.Run("RunChecked", func(t *testing.T) {
		fakeGit := filepath.Join(t.TempDir(), "git")
		if err := execfile.Write(fakeGit, []byte("#!/bin/sh\n"+strings.ReplaceAll(script, "$1", lock)+"\n"), 0o700); err != nil {
			t.Fatalf("write the fake git: %v", err)
		}
		run := NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": fakeGit})
		if _, err := run.Run(context.Background(), Command{Dir: dir, Argv: []string{"git"}, Timeout: time.Minute}); err == nil || err.Error() != "signal: killed" {
			t.Errorf("Run = %v, want the signal alone: the runner's error carries no stderr a caller has not scrubbed", err)
		}
		if _, err := RunChecked(context.Background(), run, []string{"git"}, nil, dir); err == nil || err.Error() != "run git: signal: killed\n"+said {
			t.Errorf("RunChecked = %v, want the signal and what the command said beneath it", err)
		}
	})
}

// timesOut answers a command argv starts with as one its budget ended (TimedOut, and the -1 exit a
// kill leaves), a GitHub ls-remote with a HEAD naming refs/heads/main, and every other command
// with an empty success.
type timesOut struct{ argv []string }

func (r timesOut) Timeout() time.Duration { return time.Minute }

func (r timesOut) Run(_ context.Context, command Command) (Result, error) {
	switch {
	case commandWith(command.Argv, r.argv...):
		return Result{ExitCode: -1, TimedOut: true}, nil
	case slices.Contains(command.Argv, "ls-remote"):
		return Result{Stdout: "ref: refs/heads/main\tHEAD\n"}, nil
	}
	return Result{}, nil
}

// A read whose budget ended answered nothing, so its -1 exit is no answer: the credential read
// must not treat it as a stale key and rewrite the clone's helpers, nor the repository cache as a
// HEAD that names nothing and rewrite HEAD. Each is refused as the timeout it is.
func TestAReadItsBudgetEndedIsRefusedNotReadAsAnAnswer(t *testing.T) {
	t.Parallel()
	t.Run("the shared clone's credential read", func(t *testing.T) {
		dir := t.TempDir()
		rewrote, err := ConfigureRepositoryCredential(context.Background(), timesOut{argv: []string{"git", "--git-dir=" + dir + "/.git", "config", "--get-all"}}, dir)
		if err == nil || rewrote || !strings.HasPrefix(err.Error(), "read the shared clone's credential.helper: command timed out: ") {
			t.Errorf("ConfigureRepositoryCredential with its read timed out = %t, %v; want no rewrite and the timeout refused", rewrote, err)
		}
	})
	t.Run("the repository cache's read of its HEAD", func(t *testing.T) {
		gitDir := t.TempDir()
		credential, err := newProvisioningCredential(t.TempDir(), testInstallationToken)
		if err != nil {
			t.Fatal(err)
		}
		held := &fetchCredential{remote: credential, env: credential.env, read: staticToken(testInstallationToken), held: []string{testInstallationToken}}
		run := timesOut{argv: []string{"git", "--git-dir=" + gitDir, "symbolic-ref", "--quiet"}}
		err = followHead(context.Background(), run, fetchRequest(t), gitDir, map[string]string{"refs/heads/main": strings.Repeat("a", 40)}, held, time.Now().Add(time.Minute))
		if err == nil || !strings.HasPrefix(err.Error(), "command timed out: "+strings.Join(isolatedGit, " ")+" --git-dir="+gitDir+" symbolic-ref --quiet HEAD") {
			t.Errorf("followHead with its symbolic-ref timed out = %v, want the timeout refused", err)
		}
	})
}

// killsOne answers a command argv starts with as one a signal ended after it printed said, a
// GitHub ls-remote with a HEAD naming refs/heads/main, and every other command with an empty
// success.
type killsOne struct {
	argv []string
	said string
	end  error
}

func (r killsOne) Timeout() time.Duration { return time.Minute }

func (r killsOne) Run(_ context.Context, command Command) (Result, error) {
	switch {
	case commandWith(command.Argv, r.argv...):
		return Result{ExitCode: -1, Stderr: r.said}, r.end
	case slices.Contains(command.Argv, "ls-remote"):
		return Result{Stdout: "ref: refs/heads/main\tHEAD\n"}, nil
	}
	return Result{}, nil
}

// A read a signal ended is refused naming its command, the signal and what it printed, as
// checkedResult's runs are (runFailure). The shared clone's credential read and the repository
// cache's read of its HEAD before it follows GitHub's (followHead) must keep that report too.
func TestAReadASignalEndedNamesItsCommandAndWhatItPrinted(t *testing.T) {
	t.Parallel()
	killed := exec.Command("sh", "-c", "kill -KILL $$").Run()
	const said = "fatal: could not read .git/packed-refs: Input/output error"
	t.Run("the shared clone's credential read", func(t *testing.T) {
		dir := t.TempDir()
		_, err := ConfigureRepositoryCredential(context.Background(), killsOne{argv: []string{"git", "--git-dir=" + dir + "/.git", "config", "--get-all"}, said: said, end: killed}, dir)
		if want := "read the shared clone's credential.helper: run git --git-dir=" + dir + "/.git config --get-all credential.helper: signal: killed\n" + said; err == nil || err.Error() != want {
			t.Errorf("ConfigureRepositoryCredential = %v, want %q", err, want)
		}
	})
	t.Run("the repository cache's read of its HEAD", func(t *testing.T) {
		gitDir := t.TempDir()
		credential, err := newProvisioningCredential(t.TempDir(), testInstallationToken)
		if err != nil {
			t.Fatal(err)
		}
		held := &fetchCredential{remote: credential, env: credential.env, read: staticToken(testInstallationToken), held: []string{testInstallationToken}}
		run := killsOne{argv: []string{"git", "--git-dir=" + gitDir, "symbolic-ref"}, said: said, end: killed}
		err = followHead(context.Background(), run, fetchRequest(t), gitDir, map[string]string{"refs/heads/main": strings.Repeat("a", 40)}, held, time.Now().Add(time.Minute))
		if want := "run " + strings.Join(isolatedGit, " ") + " --git-dir=" + gitDir + " symbolic-ref --quiet HEAD: signal: killed\n" + said; err == nil || err.Error() != want {
			t.Errorf("followHead = %v, want %q", err, want)
		}
	})
}

// cancelOnceExists calls cancel once path exists, which the command under test creates once it
// runs, so the cancel lands on a running command and never on one not yet started.
func cancelOnceExists(ctx context.Context, cancel context.CancelFunc, path string) {
	for ctx.Err() == nil {
		if _, err := os.Stat(path); err == nil {
			cancel()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// killPIDFile kills the process named by the PID pidFile holds, left running past a test's own
// assertions by design (a backgrounded sleep standing in for a command's own lingering child).
func killPIDFile(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// runHeldPastBudget runs run under a budget on a fake clock (fakeBudget), handing it a Starter
// that attaches a PipeHolder lifeline. The command writes command.pid in dir, then forks the
// holder. The helper waits for the holder's mark (awaitRunning) and the command's reap
// (awaitReaped), then advances the fake by budget while the child still holds the pipes.
// Only the lifeline's release then lets run answer, so an answer before it fails the row.
func runHeldPastBudget[T any](t *testing.T, dir string, budget, timeout time.Duration, name, pipes string, run func(context.Context, procgroup.Starter) T) T {
	t.Helper()
	hold, err := testexec.NewPipeLifeline()
	if err != nil {
		t.Fatalf("make the lifeline for the child holding %s: %v", pipes, err)
	}
	t.Cleanup(func() { _ = hold.Release() })
	fake, ctx := fakeBudget(t, budget)
	answered := inFlight(func() T {
		return run(ctx, withLifeline(hold, waitingPast(timeout)))
	})

	mark := testexec.PipeHolderMark(dir)
	awaitRunning(t, "the mark of the child holding "+pipes+" ("+mark+")", holderMarked(t, mark), answered)
	awaitReaped(t, filepath.Join(dir, "command.pid"))
	fake.Advance(budget)
	if len(answered) > 0 {
		t.Fatalf("%s answered %+v before its budget ended: nothing held %s past the deadline, so this run proves nothing", name, <-answered, pipes)
	}
	if err := hold.Release(); err != nil {
		t.Fatalf("release the child holding %s: %v", pipes, err)
	}
	return testwait.Receive(t, name+" once the child released "+pipes, answered)
}

// holderMarked reports whether PipeHolder has written mark, which it does once it holds the
// command's pipes. A stat error other than the mark's absence fails the row at once, where
// fileExists would read it as "not yet" and hold the wait to the test's deadline, hiding its cause.
func holderMarked(t *testing.T, mark string) func() bool {
	return func() bool {
		_, err := os.Stat(mark)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read %s: %v", mark, err)
		}
		return err == nil
	}
}

// waitingPast gives a command's wait for its output pipes (exec.Cmd's WaitDelay) span in place
// of procgroup.WaitDelay, then starts it as procgroup.NoReaper does. The row puts that wait past
// its hold, so the release, never WaitDelay's end, is what ends the run.
func waitingPast(span time.Duration) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		cmd.WaitDelay = span
		return procgroup.NoReaper(cmd)
	}
}

// withLifeline attaches the holder's read end before next starts the command.
func withLifeline(hold *testexec.PipeLifeline, next procgroup.Starter) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		if err := hold.Attach(cmd); err != nil {
			return nil, err
		}
		return next(cmd)
	}
}

// readCommandPID is the pid the command under test wrote to pidFile as its first act (`echo $$`).
func readCommandPID(t *testing.T, pidFile string) int {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	line, whole := strings.CutSuffix(string(raw), "\n")
	pid, convErr := strconv.Atoi(line)
	if err != nil || !whole || convErr != nil {
		t.Fatalf("read the command's pid from %s = %q, %v: the command writes it as its first act", pidFile, raw, errors.Join(err, convErr))
	}
	return pid
}

// awaitReaped waits until the command, which wrote its own pid to pidFile as its first act,
// has exited and been reaped: /proc/<pid> is gone once Wait has read the exit. A budget the row
// ends after this ends no part of the command, only the wait for the pipes it left held.
func awaitReaped(t *testing.T, pidFile string) {
	t.Helper()
	proc := "/proc/" + strconv.Itoa(readCommandPID(t, pidFile))
	testwait.Eventually(t, "the command's own process to be reaped ("+proc+" gone)", func() bool {
		_, err := os.Stat(proc)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read the command's own process (%s): %v", proc, err)
		}
		return os.IsNotExist(err)
	})
}
