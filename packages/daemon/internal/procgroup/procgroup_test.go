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

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestConfigureCancelMapsESRCHToErrProcessDone(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true")
	killed := Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start a trivial command: %v", err)
	}
	if _, err := cmd.Process.Wait(); err != nil {
		t.Fatalf("wait for it to exit on its own: %v", err)
	}
	if err := cmd.Cancel(); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("Cancel() on an already-finished command = %v, want an error equivalent to os.ErrProcessDone", err)
	}
	if killed() {
		t.Error("killed() = true after a Cancel that found nothing left to signal")
	}
}

func TestCancelAfterTheLeaderExitedStopsTheRestOfItsGroupAndAnswersErrProcessDone(t *testing.T) {
	requireProc(t)
	dir := t.TempDir()
	caught, trapped, pidFile := filepath.Join(dir, "member-caught"), filepath.Join(dir, "member-trapped"), filepath.Join(dir, "member.pid")
	if err := syscall.Mkfifo(trapped, 0o600); err != nil {
		t.Fatal(err)
	}
	member := `trap 'echo term >"$1"' TERM; printf 'ready\n' >"$2"; ` + childLives
	leader := `sh -c "$1" sh "$2" "$3" & echo $! >"$4"; read -r ready <"$3" || exit 2; exit 0`
	cmd := exec.CommandContext(context.Background(), "sh", "-c", leader, "sh", member, caught, trapped, pidFile)
	var spent time.Duration
	killed := configure(cmd, func() time.Time { return time.Unix(0, int64(spent)) }, func(d time.Duration) {
		testwait.Eventually(t, "the group member's record of its SIGTERM ("+caught+")", func() bool {
			_, err := os.Stat(caught)
			return err == nil
		})
		spent += d
	})
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the leader: %v", err)
	}
	group := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-group, syscall.SIGKILL) })
	testwait.Eventually(t, "the leader's own exit, left unreaped", func() bool { return zombie(group) })
	memberPID := pidOf(t, pidFile)

	err := cmd.Cancel()

	if !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("Cancel() = %v on a group whose leader had exited on its own and was not yet reaped, want an error equivalent to os.ErrProcessDone: the stop ended nothing of the command's own", err)
	}
	if killed() {
		t.Error("killed() = true for a command whose leader exited on its own before the stop")
	}
	if _, statErr := os.Stat(caught); statErr != nil {
		t.Errorf("the member the leader left in its group recorded no SIGTERM (%v): the stop must still reach the rest of the group", statErr)
	}
	if spent < StopGrace {
		t.Errorf("the stop spent %s of its %s grace on the fake clock, want all of it: the member handles SIGTERM and keeps running, so the SIGKILL must follow the grace", spent, StopGrace)
	}
	testwait.Eventually(t, fmt.Sprintf("the member (pid %d), which handles SIGTERM and keeps running, to be ended by the group's SIGKILL", memberPID), func() bool {
		return !runningUnder(t, memberPID, caught)
	})
	if err := cmd.Wait(); err != nil {
		t.Errorf("the leader's wait = %v, want its own exit 0", err)
	}
}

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
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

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

const (
	childLives     = `while :; do sleep 0.05; done`
	helperTrapped  = `: >"$2"; `
	ignoresSIGTERM = `trap '' TERM; ` + helperTrapped + childLives
	handlesSIGTERM = `trap 'echo term >"$1"; exit 0' TERM; ` + helperTrapped + childLives
	holdsALock     = `: >"$2"; trap 'rm -f "$2"; exit 0' TERM; : >"$1"; ` + childLives
)

const loadSlack = 2 * time.Second

type childRun struct {
	cmd    *exec.Cmd
	ran    <-chan error
	stop   context.CancelFunc
	killed func() bool
	out    *bytes.Buffer
}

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
	waited := make(chan struct{})
	t.Cleanup(func() { <-waited })
	killed := configureCmd(cmd)
	if err := cmd.Start(); err != nil {
		close(waited)
		t.Fatalf("start the child: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	ran := make(chan error, 1)
	done := t.Context().Done()
	go func() {
		defer close(waited)
		if reap != nil {
			select {
			case <-reap:
			case <-done:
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

func killedBySIGKILL(state *os.ProcessState) bool {
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

func requireProc(t *testing.T) {
	t.Helper()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads the command's processes from it", err)
	}
}

func runningUnder(t *testing.T, pid int, marker string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), marker)
}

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

func zombie(pid int) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	stat := string(raw)
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	return len(fields) > 0 && fields[0] == "Z"
}

type graceClock struct {
	cmd     *exec.Cmd
	elapsed atomic.Int64
	done    <-chan struct{}
	began   chan struct{}
	slept   atomic.Bool
}

func holdGrace(t *testing.T, cmd *exec.Cmd) *graceClock {
	return &graceClock{cmd: cmd, done: t.Context().Done(), began: make(chan struct{})}
}

func (c *graceClock) now() time.Time { return time.Unix(0, c.elapsed.Load()) }

func (c *graceClock) sleep(d time.Duration) {
	if c.slept.CompareAndSwap(false, true) {
		close(c.began)
	}
hold:
	for !errors.Is(syscall.Kill(-c.cmd.Process.Pid, 0), syscall.ESRCH) {
		select {
		case <-c.done:
			break hold
		case <-time.After(testwait.Poll):
		}
	}
	c.elapsed.Add(int64(d))
}

func (c *graceClock) spent() time.Duration { return time.Duration(c.elapsed.Load()) }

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

func TestAForkedHelperOfAStoppedCommandIsStoppedToo(t *testing.T) {
	requireProc(t)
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
