package launcher

import (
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

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The controller pod's drain (cleanExitedGeneration) ends what an exited generation left. A child
// the launcher holds for a wait of its own (pidGuard: the leak-check install's --help run, the
// put-back's jj and git) is no generation's, so a held child that is still running when the drain
// begins is left to finish and to its own wait, as one that has already exited is
// (TestTheControllerPodsDrainLeavesTheGuardsChildrenToTheirWaits). It runs as PID 1 of a PID
// namespace of its own, since off PID 1 the drain does nothing
// (TestControllerDrainRunningHeldPIDOneHelper).
func TestTheControllerPodsDrainLeavesARunningHeldChildToFinish(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestControllerDrainRunningHeldPIDOneHelper"))
}

// TestControllerDrainRunningHeldPIDOneHelper is TestTheControllerPodsDrainLeavesARunningHeldChildToFinish's
// body, run as PID 1.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestControllerDrainRunningHeldPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the drain helper is not PID 1")
	}
	const waiter = `sh -c 'while [ ! -e "$1" ]; do sleep 0.01; done' sh "$1"`
	for _, tc := range []struct{ name, script string }{
		{"a held child", waiter + " && exit 5; exit 9"},
		{"a held child that ignores SIGTERM", "trap '' TERM; " + waiter + " && exit 5; exit 9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := &pidGuard{}
			m := &manager{cfg: Config{StopGrace: time.Second}, guard: guard}
			released := filepath.Join(t.TempDir(), "released")
			end := endPIDOne(t)
			ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
			defer cancel()
			held := exec.CommandContext(ctx, "/bin/sh", "-c", tc.script, "sh", released)
			pid, err := guard.start(held)
			if err != nil {
				t.Fatal(err)
			}
			waitHeld := end.own(held)
			children := fmt.Sprintf("/proc/%d/task/%d/children", pid, pid)
			testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the held child's own child to start", func() bool {
				body, err := os.ReadFile(children)
				return err == nil && strings.TrimSpace(string(body)) != ""
			})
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
	t.Run("a held child that keeps forking", func(t *testing.T) {
		for round := range 20 {
			guard := &pidGuard{}
			m := &manager{cfg: Config{StopGrace: 50 * time.Millisecond}, guard: guard}
			held := exec.CommandContext(context.Background(), "/bin/sh", "-c",
				`i=0; while [ $i -lt 300 ]; do /bin/true || exit 9; i=$((i+1)); done; exit 5`)
			procgroup.Configure(held)
			pid, err := guard.start(held)
			if err != nil {
				t.Fatal(err)
			}
			stop, drained := make(chan struct{}), make(chan int)
			go func() {
				drains := 0
				for {
					select {
					case <-stop:
						drained <- drains
						return
					default:
						m.cleanExitedGeneration()
						drains++
					}
				}
			}()
			err = held.Wait()
			close(stop)
			drains := testwait.Receive(t, "the drain loop to stop", drained)
			guard.done(pid)
			if held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
				t.Fatalf("round %d: the held child reads %v (%v) after %d drains, want its own exit 5: a drain signalled a child it forked", round, held.ProcessState, err, drains)
			}
		}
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
		held := exec.CommandContext(ctx, "/bin/sh", "-c", `while [ ! -e "$1" ]; do sleep 0.01; done; exit 5`, "sh", released)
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

// Both of the guard's passes (pidGuard.reap, the drain's, and pidGuard.reapOrphans, the orphan
// reaper's) leave a held child to its own wait and reap an exited process PID 1 adopted from the
// held child's process group, since no other wait will read it: a pass that skipped that orphan
// too would leave it a zombie until some unrelated child's exit. The held child has exited before
// the pass, so a pass that reaped it would take the exit its own wait reads. The two passes reap
// the same set, and only the drain's classifies what is left, so the orphan reaper's reads no
// process's stat. It runs as PID 1, which adopts the orphan
// (TestGuardReapsAHeldGroupsOrphanPIDOneHelper).
func TestTheGuardsReapTakesAnOrphanOfAHeldChildsGroup(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestGuardReapsAHeldGroupsOrphanPIDOneHelper"))
}

// TestGuardReapsAHeldGroupsOrphanPIDOneHelper is TestTheGuardsReapTakesAnOrphanOfAHeldChildsGroup's
// body, run as PID 1, once for each of the guard's passes.
//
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
		if err := signalGeneration(0, syscall.SIGKILL); err != nil {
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

// The drain's per-process signal (signalEach, while the guard holds a child) passes over a process
// it may not signal, as kill(-1) does, rather than fail and panic PID 1, and over one already gone;
// it signals every other process of the listing, and any other error ends it with that error.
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
