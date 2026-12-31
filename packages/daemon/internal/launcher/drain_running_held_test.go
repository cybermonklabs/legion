package launcher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheControllerPodsDrainLeavesARunningHeldChildToFinish(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestControllerDrainRunningHeldPIDOneHelper"))
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestControllerDrainRunningHeldPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the drain helper is not PID 1")
	}
	const waiter = `sh -c 'echo $$ >"$2"; while [ ! -e "$1" ]; do sleep 0.01; done' sh "$1" "$2"`
	for _, tc := range []struct{ name, script string }{
		{"a held child", waiter + " && exit 5; exit 9"},
		{"a held child that ignores SIGTERM", "trap '' TERM; " + waiter + " && exit 5; exit 9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := &pidGuard{}
			m := &manager{cfg: Config{StopGrace: time.Second}, guard: guard}
			marks := t.TempDir()
			released, waiting := filepath.Join(marks, "released"), filepath.Join(marks, "waiting")
			end := endPIDOne(t)
			ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
			defer cancel()
			held := exec.CommandContext(ctx, "/bin/sh", "-c", tc.script, "sh", released, waiting)
			pid, err := guard.start(held)
			if err != nil {
				t.Fatal(err)
			}
			waitHeld := end.own(held)
			var own int
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the held child's own child to write its pid", func() bool {
				body, err := os.ReadFile(waiting)
				if err != nil {
					return false
				}
				own, err = strconv.Atoi(strings.TrimSpace(string(body)))
				return err == nil && own > 0
			})
			if _, ppid, _, ok := statStateParentAndGroup("/proc", own); !ok || ppid != pid {
				t.Fatalf("pid %d, which wrote %s, has parent %d (stat read %t), want the held child %d", own, waiting, ppid, ok, pid)
			}
			began := time.Now()
			m.cleanExitedGeneration()
			t.Logf("the drain returned after %s", time.Since(began).Round(time.Millisecond))
			if err := os.WriteFile(released, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err = waitHeld()
			guard.done(pid)
			if held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
				t.Errorf("the held child, still running when the drain began, reads %v (%v), want its own exit 5: the drain ended it or its child", held.ProcessState, err)
			}
		})
	}
	t.Run("a held child's group member that PID 1 adopted", func(t *testing.T) {
		guard := &pidGuard{}
		m := &manager{cfg: Config{StopGrace: time.Second}, guard: guard}
		marks := t.TempDir()
		end := endPIDOne(t)
		started, released, finished := filepath.Join(marks, "started"), filepath.Join(marks, "released"), filepath.Join(marks, "finished")
		ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
		defer cancel()
		held := exec.CommandContext(ctx, "/bin/sh", "-c", `( sh -c 'echo $$ >"$1"; while [ ! -e "$3" ]; do sleep 0.01; done; : >"$2"' sh "$1" "$2" "$3" & )
until [ -s "$1" ]; do sleep 0.01; done
member=$(cat "$1")
while [ ! -e "$2" ]; do kill -0 "$member" 2>/dev/null || exit 9; sleep 0.01; done
exit 5`, "sh", started, finished, released)
		procgroup.Configure(held)
		pid, err := guard.start(held)
		if err != nil {
			t.Fatal(err)
		}
		waitHeld := end.own(held)
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "PID 1 to adopt the held child's group member", func() bool {
			body, err := os.ReadFile(started)
			if err != nil {
				return false
			}
			member, err := strconv.Atoi(strings.TrimSpace(string(body)))
			_, ppid, _, ok := statStateParentAndGroup("/proc", member)
			return err == nil && ok && ppid == 1
		})
		m.cleanExitedGeneration()
		if err := os.WriteFile(released, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err = waitHeld()
		guard.done(pid)
		if held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
			t.Errorf("the held child reads %v (%v), want its own exit 5: the drain ended its group's orphan", held.ProcessState, err)
		}
	})
	t.Run("a held child that forks beside every listing", func(t *testing.T) {
		grace := 100 * time.Millisecond
		guard := &pidGuard{}
		m := &manager{cfg: Config{StopGrace: grace}, guard: guard}
		end := endPIDOne(t)
		seam := func(around func(read func() ([]int, error)) ([]int, error)) {
			guard.mu.Lock()
			defer guard.mu.Unlock()
			guard.aroundListing = around
		}
		t.Cleanup(func() { seam(nil) })
		ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
		defer cancel()
		asks, ask := ownPipe(t)
		answers, answer := ownPipe(t)
		releases, release := ownPipe(t)
		held := exec.CommandContext(ctx, "/bin/sh", "-c", `while read -r request; do
( read -r line <&3; exit 0 ) </dev/null >/dev/null &
children="$children $!"
echo "$!"
done
for child in $children; do wait "$child" || exit 9; done
exit 5`)
		held.Stdin, held.Stdout, held.ExtraFiles = asks, answer, []*os.File{releases}
		killed := procgroup.Configure(held)
		pid, err := guard.start(held)
		if err != nil {
			t.Fatal(err)
		}
		waitHeld := end.own(held)
		for _, shellEnd := range []*os.File{asks, answer, releases} {
			if err := shellEnd.Close(); err != nil {
				t.Fatal(err)
			}
		}
		// Half the bound, so that a fork's give-up is waiting when the drain's hang guard ends, and
		// the failure of a drain that never returns names both.
		until := time.Now().Add(waitBound(t) / 2)
		if err := answers.SetReadDeadline(until); err != nil {
			t.Fatal(err)
		}
		forks := &listingForks{ask: ask, answers: bufio.NewReader(answers), shell: pid, until: until, gaveUp: make(chan error, 1)}
		seam(forks.around)
		drain := func(what, why string) time.Duration {
			t.Helper()
			drained := make(chan time.Duration, 1)
			ended := make(chan struct{})
			began := time.Now()
			go func() {
				defer close(ended)
				m.cleanExitedGeneration()
				drained <- time.Since(began)
			}()
			end.join(ended)
			select {
			case took := <-drained:
				return took
			case <-time.After(waitBound(t)):
			}
			select {
			case err := <-forks.gaveUp:
				t.Fatalf("%s had not returned under the test's hang guard: %s; a fork beside its listings failed first: %v", what, why, err)
			default:
			}
			t.Fatalf("%s had not returned under the test's hang guard: %s", what, why)
			return 0
		}
		for _, call := range []string{"the first drain", "the second drain"} {
			ignoring := filepath.Join(t.TempDir(), "ignoring")
			left := exec.Command("/usr/bin/setsid", "/bin/sh", "-c", `trap '' TERM; : >"$1"; exec sleep 3600`, "sh", ignoring)
			if err := left.Start(); err != nil {
				t.Fatal(err)
			}
			waitLeft := end.own(left)
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the left process to ignore SIGTERM before "+call, func() bool {
				_, err := os.Stat(ignoring)
				return err == nil
			})
			before := forks.forks
			took := drain(call, "it did not kill the process the generation left, which ignores SIGTERM and sleeps an hour")
			select {
			case err := <-forks.gaveUp:
				t.Fatalf("%s: %v", call, err)
			default:
			}
			t.Logf("%s returned after %s, with %d children of the held child forked beside its listings", call, took.Round(time.Millisecond), forks.forks-before)
			if forks.forks == before {
				t.Fatalf("%s listed /proc with no fork of the held child beside it: its listings did not pass through the guard's aroundListing", call)
			}
			if took < grace {
				t.Errorf("%s returned after %s, want past its %s grace: the process it left ignores SIGTERM", call, took, grace)
			}
			if err := syscall.Kill(left.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
				_ = left.Process.Kill()
				t.Errorf("the process the generation left, %d, was still there after %s returned (%v): the drain did not end and reap it", left.Process.Pid, call, err)
			}
			if err := waitLeft(); !reapedByAnother(err) {
				t.Errorf("the process the generation left answered its own wait with %v after %s, want ECHILD or ESRCH: the drain did not end and reap it", err, call)
			}
		}
		for _, ourEnd := range []*os.File{release, ask} {
			if err := ourEnd.Close(); err != nil {
				t.Fatal(err)
			}
		}
		err = waitHeld()
		if held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
			if killed() {
				t.Fatalf("the held child had not exited by the case's bound after the %d children it forked beside the drains' listings were released (%v)", forks.forks, err)
			}
			t.Errorf("the held child reads %v (%v) after the %d children it forked beside the drains' listings were released, want its own exit 5: a drain signalled it or one of those children", held.ProcessState, err, forks.forks)
		}
		seam(nil)
		drain("the drain after the held child's reap", "it did not return with a held pid that has no /proc entry")
		guard.done(pid)
	})
	t.Run("what the generation left is ended around a held child", func(t *testing.T) {
		grace := 500 * time.Millisecond
		guard := &pidGuard{}
		m := &manager{cfg: Config{StopGrace: grace}, guard: guard}
		released := filepath.Join(t.TempDir(), "released")
		ignoring := filepath.Join(t.TempDir(), "ignoring")
		end := endPIDOne(t)
		ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
		defer cancel()
		held := exec.CommandContext(ctx, "/bin/sh", "-c", `while [ ! -e "$1" ]; do sleep 0.01 || exit 9; done; exit 5`, "sh", released)
		pid, err := guard.start(held)
		if err != nil {
			t.Fatal(err)
		}
		waitHeld := end.own(held)
		left := exec.Command("/usr/bin/setsid", "/bin/sh", "-c", `trap '' TERM; : >"$1"; exec sleep 3600`, "sh", ignoring)
		if err := left.Start(); err != nil {
			t.Fatal(err)
		}
		waitLeft := end.own(left)
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the left process to ignore SIGTERM", func() bool {
			_, err := os.Stat(ignoring)
			return err == nil
		})
		drained := make(chan time.Duration, 1)
		ended := make(chan struct{})
		began := time.Now()
		go func() {
			defer close(ended)
			m.cleanExitedGeneration()
			drained <- time.Since(began)
		}()
		end.join(ended)
		var took time.Duration
		select {
		case took = <-drained:
		case <-time.After(waitBound(t)):
			t.Fatal("the drain had not returned under the test's hang guard: it did not kill the process the generation left, which ignores SIGTERM and sleeps an hour")
		}
		t.Logf("the drain returned after %s", took.Round(time.Millisecond))
		if took < grace {
			t.Errorf("the drain returned after %s, want past its %s grace: the process it left ignores SIGTERM", took, grace)
		}
		if took > grace+10*time.Second {
			t.Errorf("the drain returned after %s, past its %s grace and ten seconds: it did not kill the process it left at the grace the case configured (the launcher's default is 30 s)", took, grace)
		}
		if err := syscall.Kill(left.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
			_ = guard.signalNamespace(syscall.SIGKILL)
			t.Errorf("the process the generation left, %d, was still there after the drain returned (%v): the drain did not end and reap it", left.Process.Pid, err)
		}
		if err := waitLeft(); !reapedByAnother(err) {
			t.Errorf("the process the generation left answered its own wait with %v, want ECHILD or ESRCH: the drain did not end and reap it", err)
		}
		if err := os.WriteFile(released, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err = waitHeld()
		guard.done(pid)
		if held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
			t.Errorf("the held child reads %v (%v), want its own exit 5: the drain ended it", held.ProcessState, err)
		}
	})
}

func TestTheGuardsReapTakesAnOrphanOfAHeldChildsGroup(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestGuardReapsAHeldGroupsOrphanPIDOneHelper"))
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestGuardReapsAHeldGroupsOrphanPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the reap helper is not PID 1")
	}
	for _, tc := range []struct {
		name string
		pass func(guard *pidGuard) error
	}{
		{"the drain's pass", func(guard *pidGuard) error { _, err := guard.reap(); return err }},
		{"the orphan reaper's pass", func(guard *pidGuard) error { return guard.reapOrphans() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := &pidGuard{}
			marks := t.TempDir()
			end := endPIDOne(t)
			orphanFile, released := filepath.Join(marks, "orphan"), filepath.Join(marks, "released")
			held := exec.CommandContext(context.Background(), "/bin/sh", "-c",
				`(sh -c 'while [ ! -e "$1" ]; do sleep 0.01; done' sh "$2" & echo $! >"$1"); exit 5`, "sh", orphanFile, released)
			procgroup.Configure(held)
			pid, err := guard.start(held)
			if err != nil {
				t.Fatal(err)
			}
			waitHeld := end.own(held)
			var orphan int
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the held child to exit and PID 1 to adopt its orphan", func() bool {
				body, err := os.ReadFile(orphanFile)
				if err != nil {
					return false
				}
				orphan, err = strconv.Atoi(strings.TrimSpace(string(body)))
				_, ppid, _, ok := statStateParentAndGroup("/proc", orphan)
				return err == nil && ok && ppid == 1 && zombie(pid)
			})
			if err := os.WriteFile(released, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the orphan PID 1 adopted to exit", func() bool { return zombie(orphan) })
			if err := tc.pass(guard); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(fmt.Sprintf("/proc/%d", orphan)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the held child's orphan %d is still there after the pass (%v): it stays a zombie until some unrelated child exits", orphan, err)
			}
			err = waitHeld()
			guard.done(pid)
			if held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
				t.Errorf("the held child reads %v (%v), want its own exit 5: the pass took it", held.ProcessState, err)
			}
		})
	}
}

type pidOneEnd struct {
	joins []<-chan struct{}
	waits []func()
}

func endPIDOne(t *testing.T) *pidOneEnd {
	e := &pidOneEnd{}
	t.Cleanup(func() {
		if os.Getpid() != 1 {
			t.Error("the case's end may kill(-1) only as PID 1 of its own namespace")
			return
		}
		if err := signalEverything(syscall.SIGKILL); err != nil {
			t.Error(err)
		}
		bound, stop := context.WithTimeout(context.Background(), cleanupBound(t))
		defer stop()
		for _, done := range e.joins {
			select {
			case <-done:
			case <-bound.Done():
				t.Error("a worker the case started had not returned at the teardown's bound")
			}
		}
		for _, wait := range e.waits {
			wait()
		}
		deadline, _ := bound.Deadline()
		var err error
		if !testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
			var left bool
			left, err = reapNamespace()
			return err == nil && !left
		}) {
			pids, _ := procPIDs("/proc")
			t.Errorf("the case's PID namespace holds %v at the teardown's bound (%v), want PID 1 alone", pids, err)
		}
	})
	return e
}

func (e *pidOneEnd) own(cmd *exec.Cmd) func() error {
	wait := sync.OnceValue(cmd.Wait)
	e.waits = append(e.waits, func() { _ = wait() })
	return wait
}

func (e *pidOneEnd) join(done <-chan struct{}) { e.joins = append(e.joins, done) }

func ownPipe(t *testing.T) (read, write *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = read.Close()
		_ = write.Close()
	})
	return read, write
}

type listingForks struct {
	ask     *os.File
	answers *bufio.Reader
	shell   int
	until   time.Time
	forks   int
	failed  error
	gaveUp  chan error
}

func (f *listingForks) around(read func() ([]int, error)) ([]int, error) {
	f.fork("before")
	pids, err := read()
	f.fork("after")
	return pids, err
}

func (f *listingForks) fork(beside string) {
	if f.failed != nil {
		return
	}
	if f.failed = f.forkChild(); f.failed != nil {
		f.gaveUp <- fmt.Errorf("the held child's fork %s a /proc listing gave up: %w", beside, f.failed)
		return
	}
	f.forks++
}

func (f *listingForks) forkChild() error {
	if _, err := f.ask.Write([]byte("\n")); err != nil {
		return fmt.Errorf("ask the held child %d to fork: %w", f.shell, err)
	}
	line, err := f.answers.ReadString('\n')
	if err != nil {
		return fmt.Errorf("wait for the pid the held child %d writes for its new child: %w", f.shell, err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return fmt.Errorf("the held child %d wrote %q for its new child's pid: %w", f.shell, line, err)
	}
	if !testwait.Holds(time.Until(f.until), testwait.Poll, func() bool {
		_, ppid, _, ok := statStateParentAndGroup("/proc", child)
		return ok && ppid == f.shell
	}) {
		return fmt.Errorf("pid %d, which the held child %d wrote for its new child, was not in /proc with the held child as its parent at the case's bound", child, f.shell)
	}
	return nil
}

func TestTheDrainsSignalsPassOverAProcessTheyMayNotSignal(t *testing.T) {
	t.Parallel()
	var signalled []int
	kill := func(pid int, _ syscall.Signal) error {
		signalled = append(signalled, pid)
		switch pid {
		case 11:
			return syscall.EPERM
		case 12:
			return syscall.ESRCH
		}
		return nil
	}
	if err := signalEach([]int{10, 11, 12, 13}, syscall.SIGTERM, kill); err != nil {
		t.Fatalf("signalEach answered %v, want nil: a process it may not signal, or one gone, is passed over", err)
	}
	if want := []int{10, 11, 12, 13}; !slices.Equal(signalled, want) {
		t.Errorf("signalEach signalled %v, want every process of the listing, %v", signalled, want)
	}
	signalled = nil
	failing := func(pid int, _ syscall.Signal) error {
		signalled = append(signalled, pid)
		if pid == 11 {
			return syscall.EINVAL
		}
		return nil
	}
	if err := signalEach([]int{10, 11, 12}, syscall.SIGTERM, failing); !errors.Is(err, syscall.EINVAL) || !slices.Equal(signalled, []int{10, 11}) {
		t.Errorf("signalEach answered %v after signalling %v, want EINVAL from process 11 and no signal after it", err, signalled)
	}
}
