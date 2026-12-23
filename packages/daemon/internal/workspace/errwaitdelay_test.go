package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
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

// A command that exits on its own inside its budget did not time out, even when a child still
// holds its output pipe after the budget has ended: Run's TimedOut is the budget's kill alone. A
// Run that read TimedOut from the deadline having passed would report this git's own exit 128 as a
// timeout, which transientCloneFailure never retries. The command's Timeout is a hang guard
// (testwait.Remaining), so the budget is the only deadline the run meets.
func TestRunReportsTheCommandsOwnFailureNotATimeoutWhenAChildHoldsItsOutputPastTheDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fakeGit := filepath.Join(dir, "git")
	script := "#!/bin/sh\necho 'fatal: unable to access' >&2\nsetsid sh -c '" + pipeHolder + "' sh " + shellprefix.Literal(dir) + " &\nexit 128\n"
	if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write the fake git: %v", err)
	}
	budget, timeout := time.Second, testwait.Remaining(t)
	ran := runHeldPastBudget(t, dir, budget, timeout, "Run", func(ctx context.Context, start procgroup.Starter) runAnswer {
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
// its output pipes then holds the run open: its exit is its answer. A run that read a timeout from
// the deadline having passed would report jj's own exit 3 after its budget's end as a timeout, and
// one that took exec.ErrWaitDelay for a failure would report an exit 0 whose pipes
// procgroup.WaitDelay gave up on as an error. Every command RunCommand runs answers this way: those
// of the shim's workspace read (internal/shim's openWorkspace) and of the pod launcher's
// (internal/launcher's readWith), of `legion working-copy`'s start at the issue's branch
// (cmd/legion's startWorkingCopy), and of the launcher's watchman priming (internal/launcher's
// primeWatchman).
func TestRunCommandReportsTheCommandsOwnExitWhenAChildHoldsItsPipesPastIt(t *testing.T) {
	t.Parallel()
	t.Run("an exit 3, the pipes held past the budget", func(t *testing.T) {
		dir := t.TempDir()
		budget := time.Second
		script := `echo answered; echo refused >&2; setsid sh -c '` + pipeHolder + `' sh "$1" & exit 3`
		ran := runHeldPastBudget(t, dir, budget, testwait.Remaining(t), "RunCommand", func(ctx context.Context, start procgroup.Starter) commandAnswer {
			out, err := RunCommand(ctx, start, budget, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", script, "sh", dir})
			return commandAnswer{out, err}
		})

		if ran.err == nil || !strings.Contains(ran.err.Error(), "Command failed (exit 3)") || strings.Contains(ran.err.Error(), "timed out") {
			t.Errorf("RunCommand = %q, %v; want an error naming %q and no timeout: the command exited on its own inside its %s budget, which ended while its child still held the pipes",
				ran.out, ran.err, "Command failed (exit 3)", budget)
		}
	})

	t.Run("an exit 0, the pipes held past the wait delay", func(t *testing.T) {
		dir := t.TempDir()
		hold := newPipeLifeline(t)
		script := `echo answered; echo refused >&2; setsid sh -c '` + pipeHolder + `' sh "$1" & exit 0`
		started := time.Now()
		answered := inFlight(func() commandAnswer {
			out, err := RunCommand(context.Background(), withLifeline(hold, procgroup.NoReaper), 0, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, dir, nil, []string{"sh", "-c", script, "sh", dir})
			return commandAnswer{out, err}
		})
		ran := testwait.Receive(t, "RunCommand once procgroup.WaitDelay gave up on the held pipes", answered)
		elapsed := time.Since(started)
		mark := pipeHolderMark(dir)
		testwait.Eventually(t, "the mark of the child holding the command's pipes ("+mark+")", holderMarked(t, mark))

		if elapsed < procgroup.WaitDelay {
			t.Fatalf("the run returned after %s, inside procgroup.WaitDelay: nothing held the pipe, so this run proves nothing", elapsed)
		}
		if ran.err != nil || ran.out != "answered" {
			t.Errorf("RunCommand = %q, %v after %s; want \"answered\" and no error: the command exited 0 on its own", ran.out, ran.err, elapsed)
		}
	})
}

// The commands of one request share a single budget — one workspace read, the shim's or the pod
// launcher's, or one start at the issue's branch by `legion working-copy` — so a command can find
// it already spent before it starts: that is the budget running out, reported as a timeout, never
// a failure to run.
func TestRunCommandReportsABudgetSpentBeforeItStartedAsATimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := RunCommand(ctx, procgroup.NoReaper, time.Second, time.Now(), []string{"PATH=" + os.Getenv("PATH")}, t.TempDir(), nil, []string{"sh", "-c", "exit 0"})

	if err == nil || !strings.HasPrefix(err.Error(), "Command timed out after 1 s") {
		t.Errorf("RunCommand under a spent budget = %v, want \"Command timed out after 1 s …\"", err)
	}
}

// The commands of one request share its budget, so the command the budget ends may have run for a
// small part of it while the commands before it spent the rest. The report names how long the
// budget ran and how much of that the command it ended ran, so a reader can tell the two apart.
func TestRunCommandReportsHowMuchOfTheBudgetTheCommandItEndedRan(t *testing.T) {
	t.Parallel()
	// The budget ends 3 s after the command is asked for, so a test held up to 3 s before the
	// command starts still sees it start and run.
	budget := 33 * time.Second
	started := time.Now().Add(-30 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), started.Add(budget))
	defer cancel()

	_, err := RunCommand(ctx, procgroup.NoReaper, budget, started, []string{"PATH=" + os.Getenv("PATH")}, t.TempDir(), nil, []string{"sleep", "30"})

	report := regexp.MustCompile(`^Command timed out after 33 s \(([0-9.]+) s since its budget began, ([0-9.]+) s of them in this command\): sleep 30$`)
	if err == nil {
		t.Fatal("RunCommand past its budget answered no error, want a timeout")
	}
	found := report.FindStringSubmatch(err.Error())
	if found == nil {
		t.Fatalf("RunCommand past its budget = %q, want it to match %s", err, report)
	}
	sinceBudget, _ := strconv.ParseFloat(found[1], 64)
	inCommand, _ := strconv.ParseFloat(found[2], 64)
	// The 30 s spent before the command are the budget's and not the command's, whatever the load
	// spent between the budget's start and the command's.
	if spentBefore := sinceBudget - inCommand; sinceBudget < 33 || spentBefore < 29.9 || inCommand <= 0 {
		t.Fatalf("RunCommand past its budget says %.1f s since the budget began and %.1f s in the command, want at least 33 s, of which the 30 s before the command are not the command's", sinceBudget, inCommand)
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

func runHeldPastBudget[T any](t *testing.T, dir string, budget, timeout time.Duration, name string, run func(context.Context, procgroup.Starter) T) T {
	t.Helper()
	hold := newPipeLifeline(t)
	fake, deadline := fakeBudget(t, budget)
	ctx := &derivedBudget{Context: deadline}
	started := make(chan startedProcess, 1)
	answered := inFlight(func() T {
		return run(ctx, withLifeline(hold, recordingStart(started, waitingPast(timeout))))
	})

	mark := pipeHolderMark(dir)
	awaitRunning(t, "the mark of the child holding the command's pipes ("+mark+")", holderMarked(t, mark), answered)
	awaitReaped(t, testwait.Receive(t, "the start of the command's own process", started))
	fake.Advance(budget)
	testwait.Receive(t, "the end of each context "+name+" derived from its budget", ctx.allEnded())
	if len(answered) > 0 {
		t.Fatalf("%s answered %+v before its budget ended: nothing held the command's pipes past the deadline, so this run proves nothing", name, <-answered)
	}
	if err := hold.release(); err != nil {
		t.Fatalf("release the child holding the command's pipes: %v", err)
	}
	return testwait.Receive(t, name+" once the child released the command's pipes", answered)
}

type derivedBudget struct {
	context.Context
	pending sync.WaitGroup
}

func (b *derivedBudget) AfterFunc(f func()) (stop func() bool) {
	b.pending.Add(1)
	stopAfter := context.AfterFunc(b.Context, func() {
		defer b.pending.Done()
		f()
	})
	return func() bool {
		stopped := stopAfter()
		if stopped {
			b.pending.Done()
		}
		return stopped
	}
}

func (b *derivedBudget) allEnded() <-chan struct{} {
	ended := make(chan struct{})
	go func() {
		b.pending.Wait()
		close(ended)
	}()
	return ended
}

func holderMarked(t *testing.T, mark string) func() bool {
	return func() bool {
		_, err := os.Stat(mark)
		return !notThere(t, mark, err)
	}
}

func notThere(t *testing.T, path string, err error) bool {
	t.Helper()
	switch {
	case err == nil:
		return false
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ESRCH):
		return true
	}
	t.Fatalf("read %s: %v", path, err)
	return false
}

func waitingPast(span time.Duration) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		cmd.WaitDelay = span
		return procgroup.NoReaper(cmd)
	}
}

func withLifeline(hold *pipeLifeline, next procgroup.Starter) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		if err := hold.attach(cmd); err != nil {
			return nil, err
		}
		return next(cmd)
	}
}

type startedProcess struct {
	pid   int
	start uint64
	err   error
}

func recordingStart(started chan<- startedProcess, next procgroup.Starter) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		done, err := next(cmd)
		if err == nil {
			start, readErr := memoryguard.ReadStartTime("/proc", cmd.Process.Pid)
			started <- startedProcess{cmd.Process.Pid, start, readErr}
		}
		return done, err
	}
}

func awaitReaped(t *testing.T, command startedProcess) {
	t.Helper()
	stat := "/proc/" + strconv.Itoa(command.pid) + "/stat"
	if command.err != nil {
		t.Fatalf("read the command's start time from %s as it started: %v", stat, command.err)
	}
	testwait.Eventually(t, "the command's own process to be reaped ("+stat+" gone or another process's)", func() bool {
		start, err := memoryguard.ReadStartTime("/proc", command.pid)
		return notThere(t, stat, err) || start != command.start
	})
}

const pipeHolder = `{ :; } <&3 || exit 2; { :; } >"$1/holding" || exit 2; read -r hold <&3; exit 0`

func pipeHolderMark(dir string) string {
	return filepath.Join(dir, "holding")
}

type pipeLifeline struct {
	read, write *os.File
}

func newPipeLifeline(t *testing.T) *pipeLifeline {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("make the pipe lifeline: %v", err)
	}
	l := &pipeLifeline{read: read, write: write}
	t.Cleanup(func() {
		if err := l.release(); err != nil {
			t.Errorf("release the pipe lifeline: %v", err)
		}
	})
	return l
}

func (l *pipeLifeline) attach(cmd *exec.Cmd) error {
	if len(cmd.ExtraFiles) != 0 {
		return errors.New("pipe lifeline: fd 3 requires cmd.ExtraFiles to be empty")
	}
	cmd.ExtraFiles = []*os.File{l.read}
	return nil
}

func (l *pipeLifeline) release() error {
	writeErr := l.write.Close()
	if errors.Is(writeErr, os.ErrClosed) {
		writeErr = nil
	}
	readErr := l.read.Close()
	if errors.Is(readErr, os.ErrClosed) {
		readErr = nil
	}
	return errors.Join(writeErr, readErr)
}
