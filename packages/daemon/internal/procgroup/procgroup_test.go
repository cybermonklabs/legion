package procgroup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Configure's Cancel runs in the race window between ctx firing and the process finishing on its
// own: by the time its SIGTERM reaches the group, there may be nothing left to stop. exec's
// watchCtx goroutine treats any Cancel error other than one equivalent to os.ErrProcessDone as a
// real cancellation failure — wrapping it "exec: canceling Cmd: <err>" and returning that from
// Wait even when the command's own exit was a clean success (exec.go's watchCtx) — so a raw ESRCH
// from the kill syscall must be translated, not passed through. Nothing follows that answer: a
// Cancel whose SIGTERM found no group spends no grace and sends no SIGKILL.
func TestConfigureCancelMapsESRCHToErrProcessDone(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true")
	killed := Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start a trivial command: %v", err)
	}
	if _, err := cmd.Process.Wait(); err != nil {
		t.Fatalf("wait for it to exit on its own: %v", err)
	}
	// The process, and its whole group (it is its own, and forked nothing), is already reaped:
	// Cancel's kill(-pid, SIGTERM) now finds no such process or group.
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Cancel() on an already-finished command = %v, want an error equivalent to os.ErrProcessDone", err)
	}
	if killed() {
		t.Error("killed() = true after a Cancel that found nothing left to signal")
	}
}

// killed is true when the end of the command's context made Cancel signal its group, and false
// for a command whose own process exited first, though WaitDelay then held Run open past the
// context's deadline for a child still holding the command's output pipe. The first case's sleep
// handles neither signal of Cancel's stop, so its group is gone as soon as the SIGTERM lands and
// the grace adds nothing to the run. The second case's deadline is 100 ms short of WaitDelay, so
// its Run always returns past it, while the leader still has 900 ms to exit under load: a caller
// that read a timeout from the deadline having passed would call that command's own exit a
// timeout.
func TestKilledIsWhetherTheContextsEndSignaledTheGroup(t *testing.T) {
	t.Run("cut off by its deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sleep", "30")
		killed := Configure(cmd)

		err := cmd.Run()

		if cmd.Process == nil {
			t.Fatalf("Run = %v before the command started: the deadline passed before Start, so this run proves nothing", err)
		}
		if !killed() {
			t.Errorf("killed() = false for a command its deadline cut off (Run = %v)", err)
		}
	})
	t.Run("exited before its deadline, a child holding its pipe past it", func(t *testing.T) {
		budget := WaitDelay - 100*time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30 & exit 0")
		var out bytes.Buffer
		cmd.Stdout = &out
		killed := Configure(cmd)

		started := time.Now()
		err := cmd.Run()
		elapsed := time.Since(started)
		if cmd.Process == nil {
			t.Fatalf("Run = %v before the command started: the deadline passed before Start, so this run proves nothing", err)
		}
		// The backgrounded sleep is still in the command's own process group, which outlives the
		// reaped leader while it does.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

		// The wall clock, not ctx.Err(): under load the context's own timer can fire after Run has
		// returned, and what this run needs is that the drain outlasted the deadline.
		if elapsed < budget {
			t.Fatalf("Run = %v returned after %s, inside its %s deadline: nothing held the pipe past it, so this run proves nothing", err, elapsed, budget)
		}
		if killed() {
			t.Errorf("killed() = true for a command that exited on its own before its deadline (Run = %v)", err)
		}
		if !errors.Is(err, exec.ErrWaitDelay) {
			t.Errorf("Run = %v, want exec.ErrWaitDelay: the leader exited 0 and the sleep held the pipe past WaitDelay", err)
		}
	})
}

// A Cancel whose signal fails with anything but "already gone" still counts as the context's end
// killing the command: exec then kills the process itself once WaitDelay has passed (watchCtx).
// A killed that counted only a Cancel that succeeded would call a command its deadline ended one a
// signal ended (`signal: killed`, procgroup.Err), where the old reading of the deadline called it a
// timeout.
func TestKilledCountsACancelWhoseSignalFailed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "30")
	cmd.Cancel = func() error { return syscall.EPERM }
	cmd.WaitDelay = WaitDelay
	killed := KilledByContext(cmd)

	err := cmd.Run()

	if cmd.Process == nil {
		t.Fatalf("Run = %v before the command started: the deadline passed before Start, so this run proves nothing", err)
	}
	if !killed() {
		t.Errorf("killed() = false for a command its deadline ended though Cancel's signal failed (Run = %v)", err)
	}
}

// Err is the one place both execRunner and the boot gate's probe runner read a command's real
// exit: nil for an ordinary exit (whatever its own code) and for exec.ErrWaitDelay (a clean exit
// whose I/O draining outlived WaitDelay), seen through a wrapped error too — a caller then reads
// cmd.ProcessState.ExitCode() for both. Had Err instead let exec.ErrWaitDelay through unchanged, a
// caller would propagate it as a real error, reporting a command that actually exited 0 as
// "run git: exec: WaitDelay expired before I/O complete" rather than reading its own exit code.
// A command a signal ended is the exception: it has no exit of its own, so its *exec.ExitError is
// returned unchanged, naming the signal. Anything else — the command never started, or Run failed
// some other way — is unchanged.
func TestErrRecognizesAnOrdinaryExitAndErrWaitDelayButNothingElse(t *testing.T) {
	exited := exec.Command("false").Run()
	if exited == nil {
		t.Fatal("exec.Command(\"false\").Run() = nil, want an *exec.ExitError to test against")
	}
	if err := Err(nil); err != nil {
		t.Errorf("Err(nil) = %v, want nil", err)
	}
	if err := Err(exited); err != nil {
		t.Errorf("Err(%v) = %v, want nil: an ordinary exit is not an error to propagate", exited, err)
	}
	if err := Err(exec.ErrWaitDelay); err != nil {
		t.Errorf("Err(exec.ErrWaitDelay) = %v, want nil", err)
	}
	if err := Err(fmt.Errorf("run widget: %w", exec.ErrWaitDelay)); err != nil {
		t.Errorf("Err on a wrapped ErrWaitDelay = %v, want nil (errors.Is sees through %%w)", err)
	}
	other := errors.New("workspace command is not a tool the daemon resolved at boot")
	if err := Err(other); err != other {
		t.Errorf("Err(%v) = %v, want it unchanged", other, err)
	}
	killed := exec.Command("sh", "-c", "kill -TERM $$").Run()
	var signalled *exec.ExitError
	if !errors.As(killed, &signalled) || signalled.ProcessState.Exited() {
		t.Fatalf("a shell that sent itself SIGTERM ran to %v, want an *exec.ExitError for a signal to test against", killed)
	}
	if err := Err(killed); err != killed || err.Error() != "signal: terminated" {
		t.Errorf("Err(%v) = %v, want it unchanged (signal: terminated): a killed command has no exit to read", killed, err)
	}
	if err := Err(fmt.Errorf("run widget: %w", killed)); !errors.Is(err, killed) {
		t.Errorf("Err on a wrapped signal death = %v, want it unchanged", err)
	}
}

// Ended answers an exit of the command's own as its *exec.ExitError, with the status it chose, and
// a signal's death as the signal's words and no ExitError, wrapped or not; anything else is
// neither. Its String is the slot a failure's message fills: `exit 3`, or the signal's words. An
// Ended that answered a signal's ExitError would hand its caller the status -1, which every such
// caller once printed as `exit -1` or took for an answer.
func TestEndedTellsAnExitOfTheCommandsOwnFromASignalsDeath(t *testing.T) {
	exitedThree := exec.Command("sh", "-c", "exit 3").Run()
	terminated := exec.Command("sh", "-c", "kill -TERM $$").Run()
	for _, row := range []struct {
		name       string
		err        error
		wantStatus int
		wantSignal string
		wantString string
	}{
		{"no error", nil, -2, "", ""},
		{"an exit of its own", exitedThree, 3, "", "exit 3"},
		{"a wrapped exit of its own", fmt.Errorf("run widget: %w", exitedThree), 3, "", "exit 3"},
		{"a signal's death", terminated, -2, "signal: terminated", "signal: terminated"},
		{"a wrapped signal's death", fmt.Errorf("run widget: %w", terminated), -2, "signal: terminated", "signal: terminated"},
		{"a start that failed", exec.Command("/nonexistent/widget").Run(), -2, "", ""},
		{"exec.ErrWaitDelay", exec.ErrWaitDelay, -2, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			end := Ended(row.err)
			status := -2
			if end.Exited != nil {
				status = end.Exited.ExitCode()
			}
			if status != row.wantStatus || end.Signal != row.wantSignal || end.String() != row.wantString {
				t.Errorf("Ended(%v) = status %d, signal %q, String %q; want status %d (-2: no ExitError), signal %q, String %q",
					row.err, status, end.Signal, end.String(), row.wantStatus, row.wantSignal, row.wantString)
			}
		})
	}
}

// Said puts what a command a signal ended printed beneath the signal, trimmed and wrapped or not,
// and leaves every other error as it is: an exit (its caller reads the output beside the status),
// a start that failed, nil, and a signal's death that printed nothing or only space.
func TestSaidPutsWhatACommandASignalEndedPrintedBeneathTheSignal(t *testing.T) {
	terminated := exec.Command("sh", "-c", "kill -TERM $$").Run()
	exitedThree := exec.Command("sh", "-c", "exit 3").Run()
	notStarted := exec.Command("/nonexistent/widget").Run()
	for _, row := range []struct {
		name   string
		err    error
		output string
		want   string
	}{
		{"a signal's death that printed", terminated, "  refused: no server running\n", "signal: terminated\nrefused: no server running"},
		{"a wrapped signal's death that printed", fmt.Errorf("run widget: %w", terminated), "refused", "run widget: signal: terminated\nrefused"},
		{"a signal's death that printed only space", terminated, " \n", ""},
		{"an exit that printed", exitedThree, "refused", ""},
		{"a start that failed", notStarted, "refused", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := Said(row.err, row.output)
			switch {
			case row.want == "" && got != row.err:
				t.Errorf("Said(%v, %q) = %v, want the error unchanged", row.err, row.output, got)
			case row.want != "" && (got == nil || got.Error() != row.want || !errors.Is(got, terminated)):
				t.Errorf("Said(%v, %q) = %v, want %q wrapping the signal's error", row.err, row.output, got, row.want)
			}
		})
	}
	if got := Said(nil, "refused"); got != nil {
		t.Errorf("Said(nil, …) = %v, want nil", got)
	}
}

// Run starts cmd through the caller's Starter and calls its done only once the wait has read the
// exit, which is what keeps a PID 1 reaper's hold on the child until then; a start that fails is
// answered as it is, with no wait and no done; NoReaper is cmd.Run's own start; and no Starter at
// all panics before anything starts, rather than run the command under one nobody chose.
func TestRunStartsThroughTheStarterAndIsDoneOnceTheExitIsRead(t *testing.T) {
	t.Run("a starter", func(t *testing.T) {
		cmd := exec.Command("sh", "-c", "exit 3")
		starts := 0
		var stateAtDone *os.ProcessState
		err := Run(cmd, func(started *exec.Cmd) (func(), error) {
			starts++
			if started != cmd {
				t.Errorf("the starter was given %v, want the command Run was", started)
			}
			return func() { stateAtDone = started.ProcessState }, started.Start()
		})
		if Err(err) != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 {
			t.Fatalf("Run = %v with exit %v, want the command's own exit 3", err, cmd.ProcessState)
		}
		if starts != 1 {
			t.Errorf("the starter ran %d times, want once", starts)
		}
		if stateAtDone == nil || stateAtDone.ExitCode() != 3 {
			t.Errorf("done ran with the exit %v, want it called only once the wait had read exit 3", stateAtDone)
		}
	})
	t.Run("a start that fails", func(t *testing.T) {
		cmd := exec.Command("sh", "-c", "exit 0")
		refused := errors.New("the guard refused the start")
		doneCalled := false
		err := Run(cmd, func(*exec.Cmd) (func(), error) { return func() { doneCalled = true }, refused })
		if !errors.Is(err, refused) || cmd.Process != nil || doneCalled {
			t.Fatalf("Run = %v, process %v, done called %v; want the start's own error, no process and no done", err, cmd.Process, doneCalled)
		}
	})
	t.Run("NoReaper", func(t *testing.T) {
		cmd := exec.Command("sh", "-c", "exit 4")
		if err := Run(cmd, NoReaper); Err(err) != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 4 {
			t.Fatalf("Run(NoReaper) = %v with exit %v, want the command's own exit 4", err, cmd.ProcessState)
		}
	})
	t.Run("no starter", func(t *testing.T) {
		cmd := exec.Command("sh", "-c", "exit 0")
		defer func() {
			if recover() == nil || cmd.Process != nil {
				t.Fatalf("Run(nil) started %v and did not panic, want a panic before any start", cmd.Process)
			}
		}()
		_ = Run(cmd, nil)
	})
}

// The rows below write their own children, and these are the shell pieces they share. A shell
// runs a trap when the command it is waiting for ends, so a child spends its life in a loop of
// short sleeps rather than in one long one: a signal it handles is then acted on within one sleep
// of its arrival, well inside the grace. A trap of the empty action on TERM ignores SIGTERM
// outright, and a process started under that disposition inherits it, so an ignoring child's own
// sleeps ignore SIGTERM too and only SIGKILL ends such a group.
const (
	// childLives keeps a child running until a signal ends it.
	childLives = `while :; do sleep 0.05; done`
	// helperTrapped is what a forked helper writes into the file $2 names once its own trap is
	// installed, and the piece every helper script below carries: a helper is a shell of its own,
	// which reaches its trap line some time after the fork that made it returned, so a stop sent
	// before this marker appears would find the helper under the default disposition rather than
	// under the one its script asks for.
	helperTrapped = `: >"$2"; `
	// ignoresSIGTERM is a child SIGKILL alone can end. Its $1 is a path of the test's own
	// temporary directory, which it never reads and which names it in /proc (runningUnder).
	ignoresSIGTERM = `trap '' TERM; ` + helperTrapped + childLives
	// handlesSIGTERM is a child that records its SIGTERM in the file $1 names and leaves.
	handlesSIGTERM = `trap 'echo term >"$1"; exit 0' TERM; ` + helperTrapped + childLives
	// holdsALock takes the lock $2 names before it reports that it is running by creating $1, and
	// on SIGTERM removes the lock and leaves, as a git does from its signal handler.
	holdsALock = `: >"$2"; trap 'rm -f "$2"; exit 0' TERM; : >"$1"; ` + childLives
)

// loadSlack is what a row allows a loaded machine beyond the span it measures. It is scheduling
// noise around the grace and WaitDelay, never a span anything under test may spend: a row's own
// bound is written as the grace and the delay, with this added to it.
const loadSlack = 2 * time.Second

// childRun is one child started under Configure and still running: stop ends its context, ran
// carries what Wait returned, killed is Configure's answer, and out holds everything the child
// printed, which a failure names.
type childRun struct {
	cmd    *exec.Cmd
	ran    <-chan error
	stop   context.CancelFunc
	killed func() bool
	out    *bytes.Buffer
}

// startChild starts `sh -c script sh args…` under Configure and waits for the child to report
// that it is running by creating the file args[0] names. The stop is a cancel rather than a
// deadline so that no row's measurement holds the child's own start-up: Cancel does the same work
// either way, and killed answers the same. The child's output goes to a pipe, as a real command's
// does, so a helper that outlived the stop would hold Run open the way git-remote-https does.
func startChild(t *testing.T, script string, args ...string) childRun {
	t.Helper()
	return startChildWithConfigure(t, Configure, nil, script, args...)
}

func startChildWithConfigure(t *testing.T, configureCmd func(*exec.Cmd) func() bool, reap <-chan struct{}, script string, args ...string) childRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Dir = filepath.Dir(args[0])
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	// The row's last cleanup joins the goroutine that waits for the child. It is registered before
	// configureCmd runs, so the group's SIGKILL and every release of a hold on the wait or on the
	// grace (holdGrace) run before it.
	waited := make(chan struct{})
	t.Cleanup(func() { <-waited })
	killed := configureCmd(cmd)
	if err := cmd.Start(); err != nil {
		close(waited)
		t.Fatalf("start the child: %v", err)
	}
	unheld := make(chan struct{})
	t.Cleanup(func() { close(unheld) })
	// Whatever a row leaves behind when it fails: the group is killed once the test ends, so a
	// failing row costs the machine no lingering sleep loop.
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	ran := make(chan error, 1)
	go func() {
		defer close(waited)
		// A row that passes reap holds Wait, and so the leader's reap, until reap closes or the row
		// ends. Cancel runs all the same, since exec calls it once the context ends (watchCtx).
		if reap != nil {
			select {
			case <-reap:
			case <-unheld:
			}
		}
		ran <- cmd.Wait()
	}()
	testwait.Eventually(t, "the child to report that it is running", func() bool {
		_, err := os.Stat(args[0])
		return err == nil
	})
	return childRun{cmd: cmd, ran: ran, stop: cancel, killed: killed, out: &out}
}

// wait answers what the child's Wait returned, failing the row when the run has not ended within
// bound: a stop that reached nothing would otherwise hang the row until go test's own deadline.
func (c childRun) wait(t *testing.T, bound time.Duration) error {
	t.Helper()
	select {
	case err := <-c.ran:
		return err
	case <-time.After(bound):
		t.Fatalf("the run had not ended %s after the stop, and the child printed %q", bound, c.out.String())
		return nil
	}
}

// killedBySIGKILL reports whether the child's own leader process was killed by SIGKILL, which is
// what ends a child that outlives the grace.
func killedBySIGKILL(state *os.ProcessState) bool {
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// requireProc fails the row where /proc does not answer. The rows that read the command's
// processes there, a forked helper or the leader itself, have no other way to ask, and a skip would
// leave the stop unproven.
func requireProc(t *testing.T) {
	t.Helper()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads the command's processes from it", err)
	}
}

// runningUnder reports whether pid is still running as the helper marker names. /proc/<pid>/cmdline
// holds a running process's arguments and is empty for one that has exited, whether the kernel has
// freed its entry or the leader's own death left it a zombie nobody has reaped yet. The marker, a
// path of the row's own temporary directory that the helper carries as an argument, keeps the
// answer about this row's helper rather than about whatever the kernel gave that pid next.
func runningUnder(t *testing.T, pid int, marker string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), marker)
}

// pidOf reads the pid a child wrote into path.
func pidOf(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the helper's pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("read the helper's pid from %q: %v", raw, err)
	}
	return pid
}

// zombie reports whether pid has exited and still waits for its parent to reap it: the state in
// /proc/<pid>/stat, the field after the command's name in parentheses, is Z.
func zombie(pid int) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	stat := string(raw)
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	return len(fields) > 0 && fields[0] == "Z"
}

// graceClock is the clock a row gives Cancel's grace in place of the wall clock. It moves only by
// the spans the grace sleeps, and each sleep first holds, asking kill(-pid, 0) every
// testwait.Poll, until the command's group answers ESRCH, so the time a loaded machine takes to
// run the child's handler or to reap its leader never counts as grace. The hold has no real-time
// bound of its own, since a bound would count a slow reap as grace spent, and it reports nothing,
// since it runs on exec's Cancel goroutine: the row's wait for the run's end bounds it, and the
// row's cleanup releases it. began closes as the first sleep begins.
type graceClock struct {
	cmd     *exec.Cmd
	elapsed atomic.Int64
	release chan struct{}
	began   chan struct{}
	slept   atomic.Bool
}

// holdGrace gives cmd a graceClock, whose now and sleep the row passes to configure. Call it from
// the configure function of startChildWithConfigure: its cleanup, which releases the hold, then
// runs after the row's SIGKILL of the group and before the row joins the wait for the child.
func holdGrace(t *testing.T, cmd *exec.Cmd) *graceClock {
	c := &graceClock{cmd: cmd, release: make(chan struct{}), began: make(chan struct{})}
	t.Cleanup(func() { close(c.release) })
	return c
}

func (c *graceClock) now() time.Time { return time.Unix(0, c.elapsed.Load()) }

func (c *graceClock) sleep(d time.Duration) {
	if c.slept.CompareAndSwap(false, true) {
		close(c.began)
	}
hold:
	for !errors.Is(syscall.Kill(-c.cmd.Process.Pid, 0), syscall.ESRCH) {
		select {
		case <-c.release:
			break hold
		case <-time.After(testwait.Poll):
		}
	}
	c.elapsed.Add(int64(d))
}

func (c *graceClock) spent() time.Duration { return time.Duration(c.elapsed.Load()) }

// The end of a command's context stops its whole group with SIGTERM first and SIGKILL only after
// the grace. The child here records its SIGTERM and keeps running, so it proves both halves at
// once: the record is the SIGTERM, and the SIGKILL that finally ends it cannot have been sent
// before the grace was over. A stop that sent SIGKILL alone leaves a git no chance to remove the
// lock files it holds, since SIGKILL runs no handler.
func TestAStoppedCommandGetsSIGTERMThenSIGKILLOverItsGroup(t *testing.T) {
	dir := t.TempDir()
	ready, caught := filepath.Join(dir, "ready"), filepath.Join(dir, "caught")
	child := startChild(t, `trap 'echo term >"$2"' TERM; : >"$1"; `+childLives, ready, caught)

	stopped := time.Now()
	child.stop()
	err := child.wait(t, StopGrace+WaitDelay+loadSlack)
	took := time.Since(stopped)

	if _, statErr := os.Stat(caught); statErr != nil {
		t.Errorf("the child recorded no SIGTERM (%v): the stop reached it with SIGKILL alone (Run = %v, printed %q)", statErr, err, child.out.String())
	}
	if took < StopGrace {
		t.Errorf("the run ended %s after the stop, inside the %s grace: the SIGKILL must follow the grace, not the SIGTERM (Run = %v)", took, StopGrace, err)
	}
	if !killedBySIGKILL(child.cmd.ProcessState) {
		t.Errorf("the child ended as %v, want killed by SIGKILL: it handled its SIGTERM and kept running, so the group's SIGKILL is what must end it", child.cmd.ProcessState)
	}
	if !child.killed() {
		t.Errorf("killed() = false for a command the end of its context stopped (Run = %v)", err)
	}
}

// A git removes its index.lock from its SIGTERM handler; SIGKILL runs no handler. The child here
// takes a lock before reporting that it is running, removes it on SIGTERM and exits. The lock must
// be gone when the run ends, and the grace must end without sleeping its whole span. The grace runs
// on a held clock (holdGrace), so neither scheduling nor reaping time counts as grace, and the
// run's end is bounded by the test binary's deadline alone rather than by a span of the grace's.
func TestAChildThatHandlesSIGTERMRemovesItsLockBeforeTheRunEnds(t *testing.T) {
	dir := t.TempDir()
	ready, lock := filepath.Join(dir, "ready"), filepath.Join(dir, "index.lock")
	var grace *graceClock
	child := startChildWithConfigure(t, func(cmd *exec.Cmd) func() bool {
		grace = holdGrace(t, cmd)
		return configure(cmd, grace.now, grace.sleep)
	}, nil, holdsALock, ready, lock)

	child.stop()
	err := testwait.Receive(t, "the run's end after the stop", child.ran)

	// The child took the lock before it reported that it was running, which startChild waited for,
	// so a lock that is gone here is one the child's own SIGTERM handler removed.
	if _, statErr := os.Stat(lock); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the lock the child held is still there (%v) after the run ended: the stop gave it no SIGTERM to remove it on (Run = %v)", statErr, err)
	}
	if spent := grace.spent(); spent >= StopGrace/2 {
		t.Errorf("the grace spent %s on the fake clock, want less than half the %s grace: a child that leaves on its SIGTERM must end the grace, not sit out its whole span (Run = %v)", spent, StopGrace, err)
	}
	if !child.killed() {
		t.Errorf("killed() = false for a command the end of its context stopped (Run = %v)", err)
	}
}

// An exited leader that nobody has reaped yet still answers kill(-pid, 0), so Cancel sees its group
// as there until Wait reaps it, and a loaded machine can put that reap past the whole grace. This
// row makes the reap late on purpose: it holds the child's Wait past the grace in real time, and
// the held clock must not move meanwhile, so the lock row's measure of the grace counts what Cancel
// spent once the group was gone and never the wait for a reap. Released, the reap ends the run with
// the lock gone, the stop counted as a kill and less than half the grace spent.
func TestAChildThatHandlesSIGTERMEndsTheGraceWhenItsHeldReapComes(t *testing.T) {
	requireProc(t)
	dir := t.TempDir()
	ready, lock := filepath.Join(dir, "ready"), filepath.Join(dir, "index.lock")
	var grace *graceClock
	reap := make(chan struct{})
	child := startChildWithConfigure(t, func(cmd *exec.Cmd) func() bool {
		grace = holdGrace(t, cmd)
		return configure(cmd, grace.now, grace.sleep)
	}, reap, holdsALock, ready, lock)
	leader := child.cmd.Process.Pid

	child.stop()
	testwait.Eventually(t, "the grace's first sleep, the lock's removal and the leader's exit with its reap held", func() bool {
		select {
		case <-grace.began:
		default:
			return false
		}
		_, err := os.Stat(lock)
		return errors.Is(err, os.ErrNotExist) && zombie(leader)
	})
	// The row's input, not a bound: a hold that gave up after one real grace would act inside it.
	time.Sleep(2 * StopGrace)
	if spent := grace.spent(); spent != 0 {
		t.Errorf("the grace spent %s on the held clock while the exited leader waited %s for its reap, want 0: the wait for a reap counted as grace", spent, 2*StopGrace)
	}

	close(reap)
	err := testwait.Receive(t, "the run's end once its reap was released", child.ran)
	if _, statErr := os.Stat(lock); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the lock the child held is still there (%v) after the run ended: the stop gave it no SIGTERM to remove it on (Run = %v)", statErr, err)
	}
	if spent := grace.spent(); spent >= StopGrace/2 {
		t.Errorf("the grace spent %s on the held clock, want less than half the %s grace: once the reap came the group was gone, and the grace must end there (Run = %v)", spent, StopGrace, err)
	}
	if !child.killed() {
		t.Errorf("killed() = false for a command the end of its context stopped (Run = %v)", err)
	}
}

// A child that ignores SIGTERM is still gone when the run ends: the grace is a grace and not a
// reprieve. It is alive at half the grace, which is what pins the grace's length — a stop that
// killed at once would have ended the run by then — and gone by the grace plus WaitDelay, which is
// what keeps the whole stop inside the three seconds
// TestFetchKillsGitsWholeProcessTreeWhenItsTimeoutFires (internal/workspace) allows a killed fetch.
func TestAChildThatIgnoresSIGTERMIsKilledAfterTheGrace(t *testing.T) {
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	child := startChild(t, `trap '' TERM; : >"$1"; `+childLives, ready)

	stopped := time.Now()
	child.stop()
	select {
	case err := <-child.ran:
		t.Fatalf("the run ended %s after the stop, inside half the %s grace: the child ignores SIGTERM, so a run that ended there was killed with no grace at all (Run = %v)", time.Since(stopped), StopGrace, err)
	case <-time.After(StopGrace / 2):
	}
	err := child.wait(t, StopGrace/2+WaitDelay+loadSlack)
	took := time.Since(stopped)

	if took < StopGrace {
		t.Errorf("the run ended %s after the stop, inside the %s grace (Run = %v)", took, StopGrace, err)
	}
	if !killedBySIGKILL(child.cmd.ProcessState) {
		t.Errorf("the child ended as %v, want killed by SIGKILL: it ignores SIGTERM, so nothing else can have ended it", child.cmd.ProcessState)
	}
	if !child.killed() {
		t.Errorf("killed() = false for a command the end of its context stopped (Run = %v)", err)
	}
}

// A helper the command forked is in the command's own group, and both signals of the stop are sent
// to that group: the helper gets the SIGTERM, and where it ignores it, the group's SIGKILL ends it
// too. The leader ignores SIGTERM in both cases, so what ends the leader is that same SIGKILL at
// the end of the grace — and os/exec's own kill, at the end of WaitDelay, would reach the leader
// alone (watchCtx), leaving the helper running, which is a git-remote-https holding the command's
// pipes open forever.
func TestAForkedHelperOfAStoppedCommandIsStoppedToo(t *testing.T) {
	requireProc(t)
	// $1 is the ready file, $2 the helper's own script, $3 the path the helper carries, $4 the file
	// the leader writes the helper's pid into, and $5 the marker the helper writes once its own
	// trap is installed (helperTrapped). The helper is forked before the leader ignores SIGTERM,
	// because a shell cannot trap a signal that was already ignored when it started: the
	// disposition is inherited across fork and exec, so a helper forked after that line could only
	// ignore SIGTERM too, whatever its own script says. The fork returns as soon as the helper
	// exists, which is before that helper's own shell has run its trap line, so the leader waits
	// for the helper's marker before it writes the ready file: the stop lands after the ready file,
	// which the leader writes once all three dispositions are in place. A stop that raced the
	// helper's trap would say nothing about the stop under test — the handling helper would die of
	// the group's SIGTERM with no record of it, and the ignoring helper would be ended by that same
	// SIGTERM rather than outliving it, which is the opposite error and just as silent.
	leader := `sh -c "$2" sh "$3" "$5" & echo $! >"$4"; trap '' TERM; until [ -e "$5" ]; do sleep 0.01; done; : >"$1"; ` + childLives

	t.Run("a helper that ignores SIGTERM is killed with the group", func(t *testing.T) {
		dir := t.TempDir()
		ready, marker := filepath.Join(dir, "ready"), filepath.Join(dir, "deaf-helper")
		pidFile, trapped := filepath.Join(dir, "helper.pid"), filepath.Join(dir, "helper-trapped")
		child := startChild(t, leader, ready, ignoresSIGTERM, marker, pidFile, trapped)
		helper := pidOf(t, pidFile)

		child.stop()
		err := child.wait(t, StopGrace+WaitDelay+loadSlack)

		if !testwait.Holds(loadSlack, testwait.Poll, func() bool { return !runningUnder(t, helper, marker) }) {
			t.Errorf("the helper (pid %d) was still running %s after the run ended: the stop reached the leader alone (Run = %v)", helper, loadSlack, err)
		}
	})

	t.Run("a helper that handles SIGTERM gets it", func(t *testing.T) {
		dir := t.TempDir()
		ready, marker := filepath.Join(dir, "ready"), filepath.Join(dir, "helper-caught")
		pidFile, trapped := filepath.Join(dir, "helper.pid"), filepath.Join(dir, "helper-trapped")
		child := startChild(t, leader, ready, handlesSIGTERM, marker, pidFile, trapped)
		helper := pidOf(t, pidFile)

		child.stop()
		err := child.wait(t, StopGrace+WaitDelay+loadSlack)

		if _, statErr := os.Stat(marker); statErr != nil {
			t.Errorf("the helper recorded no SIGTERM (%v): the group's SIGTERM must reach a forked helper too, not only the group's SIGKILL (Run = %v)", statErr, err)
		}
		if !testwait.Holds(loadSlack, testwait.Poll, func() bool { return !runningUnder(t, helper, marker) }) {
			t.Errorf("the helper (pid %d) was still running %s after the run ended (Run = %v)", helper, loadSlack, err)
		}
	})
}
