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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
			m := &manager{cfg: Config{ReapOrphans: true}, guard: guard, scope: 1}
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
			if err := m.endScope(1); err != nil {
				t.Fatal(err)
			}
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
	t.Run("what the generation left is ended around a held child", func(t *testing.T) {
		guard := &pidGuard{}
		m := &manager{cfg: Config{ReapOrphans: true}, guard: guard, scope: 1}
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
		if err := m.endScope(1); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(left.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
			_ = left.Process.Kill()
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

// PID 1 ends every other process of its PID namespace for launcher_end_children of its own
// activation: a child, a child in a process group of its own with its child, and an orphan PID 1
// adopted. For another activation it ends none, and a launcher that is not PID 1 ends none.
func TestEndChildrenEndsEveryOtherProcessOfTheActivation(t *testing.T) {
	t.Parallel()
	activation := func() (string, error) { return "act-1", nil }
	if got := endChildren(shimwire.LauncherEndChildren{ID: "e1", ActivationUID: "act-1"}, activation, time.Second); got.Ended || !strings.Contains(got.Error, "PID 1") {
		t.Fatalf("endChildren outside PID 1 = %+v, want nothing ended and the reason", got)
	}
	t.Logf("%s", runAsPIDOne(t, "TestEndChildrenPIDOneHelper"))
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestEndChildrenPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the end-children helper is not PID 1")
	}
	endPIDOne(t)
	child := exec.Command("sleep", "600")
	group := exec.Command("sh", "-c", "sleep 600 & wait")
	group.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	for _, command := range []*exec.Cmd{child, group} {
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
	}
	if err := exec.Command("sh", "-c", "sleep 600 & exit 0").Run(); err != nil {
		t.Fatal(err)
	}
	others := func() []int {
		pids, err := procPIDs("/proc")
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(pids, func(pid int) bool { return pid == 1 })
	}
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the four processes", func() bool { return len(others()) >= 4 })
	activation := func() (string, error) { return "act-1", nil }
	if got := endChildren(shimwire.LauncherEndChildren{ID: "e0", ActivationUID: "act-2"}, activation, 5*time.Second); got.Ended || got.ActivationUID != "act-1" || got.Error == "" {
		t.Fatalf("endChildren for another activation = %+v, want nothing ended, the activation PID 1 runs and the reason", got)
	}
	if left := others(); len(left) < 4 {
		t.Fatalf("a request for another activation left only %v of the four processes", left)
	}
	got := endChildren(shimwire.LauncherEndChildren{ID: "e1", ActivationUID: "act-1"}, activation, 5*time.Second)
	if !got.Ended || got.ActivationUID != "act-1" || got.Error != "" || got.ID != "e1" {
		t.Fatalf("endChildren for PID 1's activation = %+v, want its children ended", got)
	}
	if left := others(); len(left) != 0 {
		t.Fatalf("after endChildren the PID namespace holds %v beside PID 1", left)
	}
}
