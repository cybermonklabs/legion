package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// inFlight runs f on a goroutine of its own and answers the channel its answer arrives on, for a
// row that waits, under a bound of its own (testwait.Receive), for a call that may never return.
func inFlight[T any](f func() T) <-chan T {
	answered := make(chan T, 1)
	go func() { answered <- f() }()
	return answered
}

// answer is what a call answered (RunCommand's output, or a Runner's Result) and its error, for
// a row that waits for the answer on a channel (inFlight).
type answer[T any] struct {
	value T
	err   error
}

// fakeBudget is a budget of span on a clock the row moves itself (clocktest.Fake): its context
// ends once the row advances the clock by span, and never by the wall clock, so a command that a
// loaded machine is slow to start is never cut off before it runs. It is cancelled when the row
// ends. A row whose budget's end stops the command also hands the fake to the stop's grace
// (procgroup.ConfigureOn), and does not move it after the budget's end but to end the grace of a
// command that ignores SIGTERM, so a command a loaded machine is slow to run the SIGTERM handler
// of is never SIGKILLed for it either.
func fakeBudget(t *testing.T, span time.Duration) (*clocktest.Fake, context.Context) {
	fake := clocktest.New(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	ctx, cancel := fake.WithTimeout(context.Background(), span)
	t.Cleanup(cancel)
	return fake, ctx
}

// awaitRunning waits until running reports that the command under test runs, which the command
// shows once it has started (a file it writes, a lock it takes, the mark of a child it leaves
// holding its pipes), and fails the row when the run answered first: a command that never ran
// proves nothing about what its budget's end does. A row ends its budget (fakeBudget) only after
// this, so however long the machine takes to start the command, the budget cannot end before the
// command runs.
func awaitRunning[T any](t *testing.T, what string, running func() bool, answered <-chan T) {
	t.Helper()
	testwait.Eventually(t, what+", or the run's answer", func() bool { return running() || len(answered) > 0 })
	if !running() {
		t.Fatalf("the run answered %+v before %s, so this run proves nothing", <-answered, what)
	}
}

// fileExists is awaitRunning's running for a command that writes path once it runs. A stat error
// other than the file's absence fails the row at once: read as "not yet", it would hold the wait
// to the test's deadline and hide its cause.
func fileExists(t *testing.T, path string) func() bool {
	return func() bool {
		_, err := os.Stat(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read %s: %v", path, err)
		}
		return err == nil
	}
}

// commandLives keeps a test's command running until a signal ends it. A shell runs a trap when the
// command it is waiting for ends, so the command waits in a loop of short foreground sleeps rather
// than in one long one: a SIGTERM it handles is then acted on within one sleep of its arrival,
// well inside the grace. The sleeps are foreground, and never a loop of `sleep & wait $!`: a
// `wait` returns on the group's own SIGTERM and the loop then forks its next sleep, which that
// signal has already passed by, so a trap that leaves would leave that sleep behind holding the
// command's output pipes. A trap of the empty action on TERM ignores SIGTERM outright, and a
// process started under that disposition inherits it, so an ignoring command's own sleeps and
// helpers ignore SIGTERM too.
//
// It gives up after a minute, which no row here reaches: each row ends its budget as soon as the
// command reports that it runs, so the stop under test is what ends each of these commands. It is
// what a run whose stop never came leaves behind — a command that ignores SIGTERM stays until
// something kills it, and a failing row has nothing left to kill it with.
const commandLives = `ticks=0; while [ "$ticks" -lt 1200 ]; do sleep 0.05; ticks=$((ticks+1)); done`

// RunCommand's jj and git are stopped the way execRunner's are: the budget's end sends SIGTERM to
// the command's own process group (procgroup.ConfigureOn), waits the grace, and sends SIGKILL only
// after it. The three cases are the three things that stop is: a command that handles SIGTERM
// removes the lock it holds and the grace ends as it leaves; a helper the command forked is
// stopped with it, which only a group can do; and a command that handles SIGTERM and exits 0 at
// the end of its budget is still reported as a timeout rather than as a command that could not be
// run, which is execRunner.Run reading its kill before it propagates the run's own error.
//
// Each budget is a second on a fake clock (fakeBudget), which the case moves past the budget once
// the command reports that it runs (awaitRunning), and the stop's grace reads the same clock. A
// budget of a real second can end before the command runs whenever the machine takes that second
// to start the shell, and a grace of a real second can end before the command has run its SIGTERM
// handler, each failing the row with nothing wrong in the stop.
func TestRunCommandStopsItsCommandTheSameWay(t *testing.T) {
	t.Parallel()
	environment := []string{"PATH=" + os.Getenv("PATH")}

	t.Run("a command that handles SIGTERM removes its lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		lock, ready := filepath.Join(dir, "index.lock"), filepath.Join(dir, "ready")
		budget := time.Second
		fake, ctx := fakeBudget(t, budget)
		// The lock is taken before the command reports that it is running, so a lock that is gone
		// at the end is one the command's own SIGTERM handler removed.
		script := `: >"$1"; trap 'rm -f "$1"; exit 0' TERM; : >"$2"; ` + commandLives

		answered := inFlight(func() answer[string] {
			out, err := runCommandOn(ctx, procgroup.NoReaper, fake.Now, budget, time.Now(), environment, dir, nil, []string{"sh", "-c", script, "sh", lock, ready})
			return answer[string]{out, err}
		})
		awaitRunning(t, "the command's report that it runs ("+ready+")", fileExists(t, ready), answered)
		fake.Advance(budget)
		// The grace reads fake, which stands still from here on, so only the group's departure can
		// end it: a run that answers is one whose grace ended as the command left on its SIGTERM,
		// rather than one that sat out procgroup.StopGrace.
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
		// Both ignore SIGTERM, so the group's SIGKILL after the grace is what ends them, and the
		// helper carries a path of this row's own temporary directory, which is what names it in
		// /proc. Without a group of its own the command's own kill reaches the leader alone and
		// this helper — a git-remote-https, in a real fetch — keeps running with the pipes open.
		// The helper is forked before the command ignores SIGTERM: the ignore is inherited across
		// fork and exec, and a shell cannot trap a signal that was already ignored when it
		// started, so a helper forked after that line would ignore SIGTERM whatever its own script
		// says, and this row would prove nothing about the helper's own disposition.
		//
		// The fork returns as soon as the helper exists, which is before that helper's own shell
		// has reached its trap line, so the helper writes a marker of its own once the ignore is
		// installed and the leader waits for it before it reports that it is running: the budget's
		// SIGTERM lands after the ready file, so it finds the helper under the disposition its
		// script asks for. A stop that raced that line would end the helper with the group's
		// SIGTERM rather than leave it to the SIGKILL, and this row — which reads only that the
		// helper is gone — would pass on the opposite of what it claims.
		//
		// The helper runs for as long as its trapped file does, which is until the row's temporary
		// directory is removed, and not for commandLives' minute: the row waits for it to be gone
		// for a share of what is left of the test binary's deadline (testwait.Until), which is
		// longer than a minute, so a helper that lived a minute would leave on its own inside that
		// wait, and a stop that missed it would pass.
		helper := `trap '' TERM; : >"$2"; while [ -e "$2" ]; do sleep 0.05; done`
		script := `sh -c "$2" sh "$3" "$4" & trap '' TERM; until [ -e "$4" ]; do sleep 0.01; done; : >"$1"; ` + commandLives

		// The grace reads fake, and its first reading sets its end, so once the grace has begun the
		// row moves fake past that end, and the group's SIGKILL follows.
		began := make(chan struct{})
		var beginning sync.Once
		graceNow := func() time.Time {
			now := fake.Now()
			beginning.Do(func() { close(began) })
			return now
		}
		started := time.Now()
		answered := inFlight(func() answer[string] {
			out, err := runCommandOn(ctx, procgroup.NoReaper, graceNow, budget, started, environment, dir, nil, []string{"sh", "-c", script, "sh", ready, helper, marker, trapped})
			return answer[string]{out, err}
		})
		awaitRunning(t, "the command's report that it runs ("+ready+")", fileExists(t, ready), answered)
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
		// The trap's action is one single-quoted word, so a `'` in the lock's path cannot end it.
		script := "#!/bin/sh\n: >\"" + lock + "\"\ntrap " + shellprefix.Literal("rm -f \""+lock+"\"; exit 0") + " TERM\n: >\"" + ready + "\"\n" + commandLives + "\n"
		if err := execfile.Write(fakeGit, []byte(script), 0o700); err != nil {
			t.Fatalf("write the fake git: %v", err)
		}
		// The budget is the caller's context's: execRunner bounds the command by a context derived
		// from it, so the budget's end stops the git as the end of its own Timeout would, and Run
		// reads both the same way. The Timeout itself is the row's share of what is left of the
		// test binary's deadline (testwait.Remaining), a bound of real time the row never reaches.
		// The stop's grace reads fake too (execRunner.graceNow), which stands still once the budget
		// has ended, so only the git's leaving on its SIGTERM ends the grace.
		budget, timeout := time.Second, testwait.Remaining(t)
		fake, ctx := fakeBudget(t, budget)
		run := NewRunner(procgroup.NoReaper, timeout, map[string]string{"git": fakeGit}).(execRunner)
		run.graceNow = fake.Now

		started := time.Now()
		answered := inFlight(func() answer[Result] {
			result, err := run.Run(ctx, Command{Dir: dir, Argv: []string{"git"}, Timeout: timeout})
			return answer[Result]{result, err}
		})
		awaitRunning(t, "the git's report that it runs ("+ready+")", fileExists(t, ready), answered)
		fake.Advance(budget)
		ran := testwait.Receive(t, "the git's run once its budget ended", answered)
		result, err := ran.value, ran.err
		elapsed := time.Since(started)

		// exec reports a command whose Cancel succeeded and which then exited cleanly as the
		// context's error, so a Run that propagated that error before reading its own kill would
		// report this git as one it could not run, and transientCloneFailure would read the next
		// such clone as a retryable failure rather than as the timeout it is.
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
