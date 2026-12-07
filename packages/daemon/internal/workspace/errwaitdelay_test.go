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

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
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
	script := "#!/bin/sh\necho done\nsleep 3 & echo $! >" + pidFile + "\nexit 0\n"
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

// A command that exits on its own inside its budget did not time out, however long a child still
// holding its output pipe then holds Run open past the budget's end. The budget is the caller's
// context's, on a fake clock (fakeBudget) that the row ends only once the git's own process is
// gone (awaitReaped), while a child the git left outside its process group still holds the pipe,
// which that child lets go only when the row releases it after the end (pipeHolder). So the run
// is still open when its budget ends, in every run and under any load: a Run that read TimedOut
// from the deadline having passed would report this git's own exit 128 as a timeout, and a clone
// that failed transiently inside the last WaitDelay of its budget, git-remote-https still holding
// the pipe, would read as timed out, which transientCloneFailure never retries. The command's own
// Timeout and its WaitDelay (waitingPast) are the row's share of what is left of the test binary's
// deadline (testwait.Remaining), bounds of real time the row never reaches, so neither ends the
// run before the release does.
func TestRunReportsTheCommandsOwnFailureNotATimeoutWhenAChildHoldsItsOutputPastTheDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	t.Cleanup(func() { _ = letGo(dir) })
	pidFile := filepath.Join(dir, "git.pid")
	fakeGit := filepath.Join(dir, "git")
	script := "#!/bin/sh\necho $$ >\"" + pidFile + "\"\necho 'fatal: unable to access' >&2\nsetsid sh -c '" + pipeHolder + "' sh \"" + dir + "\" &\nexit 128\n"
	if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake git: %v", err)
	}
	budget, timeout := time.Second, testwait.Remaining(t)
	fake, ctx := fakeBudget(t, budget)
	run := NewRunner(waitingPast(timeout), timeout, map[string]string{"git": fakeGit})

	answered := inFlight(func() runAnswer {
		result, err := run.Run(ctx, Command{Dir: dir, Argv: []string{"git"}, Timeout: timeout})
		return runAnswer{result, err}
	})
	awaitRunning(t, "the mark of the child holding the git's pipe ("+dir+"/holding)", fileExists(filepath.Join(dir, "holding")), answered)
	awaitReaped(t, pidFile)
	fake.Advance(budget)
	if len(answered) > 0 {
		t.Fatalf("Run answered %+v before its budget ended: nothing held the pipe past the deadline, so this run proves nothing", <-answered)
	}
	if err := letGo(dir); err != nil {
		t.Fatalf("release the child holding the git's pipe: %v", err)
	}
	ran := testwait.Receive(t, "Run once the child holding the git's pipe let it go", answered)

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
	script := "#!/bin/sh\n: >" + started + "\nexec sleep 30\n"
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
// its output pipes then holds the run open: its exit is its answer. In the first case the budget
// ends, on a fake clock (fakeBudget), only once the command's own process is gone (awaitReaped),
// while its child still holds the pipes, which the child lets go only when the row releases it
// after that end (pipeHolder), and the command's WaitDelay is past the hold (waitingPast): so the
// run is still open when its budget ends, under any load, and a run that read a timeout from the
// deadline having passed would report jj's own exit 3 as a timeout. In the second the command
// exits 0 and its budget never ends; its child holds the pipes until procgroup.WaitDelay gives up
// on them, and a run that took exec.ErrWaitDelay for a failure would report that success as an
// error. (Ported with RunCommand's own semantics from the shim's runAdoptionCommand, which the
// adoption now reaches through RunCommand.)
func TestRunCommandReportsTheCommandsOwnExitWhenAChildHoldsItsPipesPastIt(t *testing.T) {
	t.Parallel()
	budget := time.Second
	// runHeld starts, through RunCommand with start and under budget on a fake clock, a command
	// that writes its pid to command.pid in the row's directory, prints, leaves pipeHolder's child
	// holding its pipes, and exits with exit; it answers once that child holds them.
	runHeld := func(t *testing.T, exit int, start procgroup.Starter) (string, *clocktest.Fake, <-chan commandAnswer) {
		t.Helper()
		dir := t.TempDir()
		t.Cleanup(func() { _ = letGo(dir) })
		fake, ctx := fakeBudget(t, budget)
		script := `echo $$ >"$1/command.pid"; echo answered; echo refused >&2; setsid sh -c '` + pipeHolder + `' sh "$1" & exit ` + strconv.Itoa(exit)
		answered := inFlight(func() commandAnswer {
			out, err := RunCommand(ctx, start, budget, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", script, "sh", dir})
			return commandAnswer{out, err}
		})
		awaitRunning(t, "the mark of the child holding the command's pipes ("+dir+"/holding)", fileExists(filepath.Join(dir, "holding")), answered)
		return dir, fake, answered
	}

	t.Run("an exit 3, the pipes held past the budget", func(t *testing.T) {
		dir, fake, answered := runHeld(t, 3, waitingPast(testwait.Remaining(t)))
		awaitReaped(t, filepath.Join(dir, "command.pid"))
		fake.Advance(budget)
		if len(answered) > 0 {
			t.Fatalf("RunCommand answered %+v before its budget ended: nothing held the pipes past it, so this run proves nothing", <-answered)
		}
		if err := letGo(dir); err != nil {
			t.Fatalf("release the child holding the command's pipes: %v", err)
		}
		ran := testwait.Receive(t, "RunCommand once the child holding the command's pipes let them go", answered)

		if ran.err == nil || !strings.Contains(ran.err.Error(), "Command failed (exit 3)") || strings.Contains(ran.err.Error(), "timed out") {
			t.Errorf("RunCommand = %q, %v; want an error naming %q and no timeout: the command exited on its own inside its %s budget, which ended while its child still held the pipes",
				ran.out, ran.err, "Command failed (exit 3)", budget)
		}
	})

	t.Run("an exit 0 inside the budget", func(t *testing.T) {
		started := time.Now()
		_, _, answered := runHeld(t, 0, procgroup.NoReaper)
		ran := testwait.Receive(t, "RunCommand once procgroup.WaitDelay gave up on the held pipes", answered)
		elapsed := time.Since(started)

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

// A read whose budget ended answered nothing, so its -1 exit is no answer: the credential read was
// read as a stale key, which rewrote the clone's helpers, and the repository cache's read of its
// HEAD as a HEAD that names nothing, which rewrote HEAD. Each is now refused as the timeout it is.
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
// checkedResult's runs are (runFailure), where these two wrapped the bare signal: the shared clone's
// credential read, and the repository cache's read of its HEAD before it follows GitHub's
// (followHead), which was `signal: killed` alone.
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

// pipeHolder is the shell program of a child that holds its command's output pipes past the
// command's own exit, started by the command as `setsid sh -c "$pipeHolder" sh DIR &`, DIR being
// the row's temporary directory. setsid takes it out of the command's process group, so no stop of
// that group reaches it: a budget that ends once the command is reaped finds no group left to
// signal (procgroup.Configure's Cancel answers os.ErrProcessDone), whichever moment exec reads that
// end at. It writes DIR/holding as its first act, once it is out of the group, and holds the pipes
// until the row writes DIR/release (letGo) or removes DIR.
const pipeHolder = `: >"$1/holding"; while [ ! -e "$1/release" ] && [ -d "$1" ]; do sleep 0.01; done`

// letGo writes the release pipeHolder's child in dir waits for.
func letGo(dir string) error {
	return os.WriteFile(filepath.Join(dir, "release"), nil, 0o600)
}

// waitingPast is a Starter that gives its command's wait for the output pipes (exec.Cmd's
// WaitDelay) span in place of procgroup.WaitDelay, then starts it as procgroup.NoReaper does: a
// row whose child holds the pipes until the row lets it go gives that wait a span past the hold,
// so the release, never WaitDelay's end, is what ends the run.
func waitingPast(span time.Duration) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		cmd.WaitDelay = span
		return procgroup.NoReaper(cmd)
	}
}

// writtenPID is the pid the command under test wrote to pidFile as its first act (`echo $$`).
func writtenPID(t *testing.T, pidFile string) int {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	line, whole := strings.CutSuffix(string(raw), "\n")
	pid, convErr := strconv.Atoi(line)
	if err != nil || !whole || convErr != nil {
		t.Fatalf("read the command's pid from %s = %q, %v: the command writes it as its first act", pidFile, raw, errors.Join(err, convErr))
	}
	return pid
}

// awaitReaped waits until the command under test, which wrote its own pid to pidFile as its first
// act, has exited and been reaped: /proc/<pid> is gone once Wait has read the exit. A budget the
// row ends after this ends no part of the command, only the wait for the pipes it left held.
func awaitReaped(t *testing.T, pidFile string) {
	t.Helper()
	proc := "/proc/" + strconv.Itoa(writtenPID(t, pidFile))
	testwait.Eventually(t, "the command's own process to be reaped ("+proc+" gone)", func() bool {
		_, err := os.Stat(proc)
		return os.IsNotExist(err)
	})
}
