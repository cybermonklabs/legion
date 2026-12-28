//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	ompProofSupervisorEnv = "LEGION_TEST_OMP_PROOF_SUPERVISOR"
	ompProofHomeEnv       = "LEGION_TEST_OWNED_OMP_HOME"
	ompProofControlLock   = "LEGION_TEST_OMP_PROOF_CONTROL_LOCK"
	ompProofByParentEnv   = "LEGION_TEST_OMP_PROOF_CHILDREN_BY_PARENT"
)

var ompProofHome = os.Getenv(ompProofHomeEnv)
var ompProofLock = os.Getenv(ompProofControlLock)

func init() {
	if os.Getenv(ompProofSupervisorEnv) != "1" {
		return
	}
	if err := superviseOmpProof(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

const ompProofSpan = 20 * time.Minute

func runOwnedOmpProof(t *testing.T, proof func(string)) {
	t.Helper()
	if ompProofHome != "" {
		proof(ompProofHome)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^" + regexp.QuoteMeta(t.Name()) + "$", "-test.v"}
	remaining := testwait.Bounded(t, ompProofSpan, testwait.Margin)
	if remaining <= 0 {
		t.Fatal("the proof deadline expired before the supervisor started")
	}
	args = append(args, "-test.timeout="+remaining.String())
	cmd := exec.Command(self, args...)
	cmd.Env = append(os.Environ(), ompProofSupervisorEnv+"=1", "GO_TEST_RUN_FROM_BAZEL=", "LEGION_E2E_STEP_MODELS_EVIDENCE=")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run the proof in its own process group: %v", err)
	}
}

func superviseOmpProof() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("own the proof's detached processes: %w", err)
	}
	home, err := os.MkdirTemp("", "legion-omp-")
	if err != nil {
		return err
	}
	worker := exec.Command(os.Args[0], os.Args[1:]...)
	worker.Env = append(os.Environ(), ompProofSupervisorEnv+"=", ompProofHomeEnv+"="+home)
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	proofErr := worker.Run()
	children := ompProofChildren
	if os.Getenv(ompProofByParentEnv) == "1" {
		children = ompProofChildrenByParent
	}
	if err := drainOmpProofChildren(time.Now().Add(10*time.Second), children); err != nil {
		return errors.Join(proofErr, fmt.Errorf("leave Oh My Pi home %s in place: %w", home, err))
	}
	if err := os.RemoveAll(home); err != nil {
		return errors.Join(proofErr, fmt.Errorf("remove the stopped proof's Oh My Pi home %s: %w", home, err))
	}
	return proofErr
}

func drainOmpProofChildren(deadline time.Time, children func() ([]int, error)) error {
	var failed error
	if !testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
		for {
			pid, err := unix.Wait4(-1, nil, unix.WNOHANG|unix.WALL, nil)
			switch {
			case errors.Is(err, unix.ECHILD):
				return true
			case errors.Is(err, unix.EINTR):
				continue
			case err != nil:
				failed = err
				return true
			}
			if !time.Now().Before(deadline) {
				return false
			}
			if pid != 0 {
				continue
			}
			failed = killOmpProofChildren(children)
			return failed != nil
		}
	}) {
		return errors.New("the proof still owns children after shutdown")
	}
	return failed
}

func killOmpProofChildren(children func() ([]int, error)) error {
	pids, err := children()
	if err != nil {
		return err
	}
	for _, pid := range pids {
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			return fmt.Errorf("hold proof child %d: %w", pid, err)
		}
		var info unix.Siginfo
		err = unix.Waitid(unix.P_PIDFD, fd, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
		if err != nil {
			_ = unix.Close(fd)
			if errors.Is(err, unix.ECHILD) {
				continue
			}
			return fmt.Errorf("confirm ownership of proof child %d: %w", pid, err)
		}
		err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		_ = unix.Close(fd)
		if err != nil && !errors.Is(err, unix.ESRCH) {
			return fmt.Errorf("stop proof child %d: %w", pid, err)
		}
	}
	return nil
}

func ompProofChildren() ([]int, error) {
	children, listed, err := listedOmpProofChildren()
	if err != nil || listed {
		return children, err
	}
	return ompProofChildrenByParent()
}

func listedOmpProofChildren() ([]int, bool, error) {
	const tasks = "/proc/self/task"
	threads, err := os.ReadDir(tasks)
	if err != nil {
		return nil, false, err
	}
	var pids []int
	listed := false
	for _, thread := range threads {
		children, err := os.ReadFile(filepath.Join(tasks, thread.Name(), "children"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		listed = true
		for child := range strings.FieldsSeq(string(children)) {
			pid, err := strconv.Atoi(child)
			if err != nil || pid <= 0 {
				return nil, false, fmt.Errorf("invalid child PID %q", child)
			}
			pids = append(pids, pid)
		}
	}
	return pids, listed, nil
}

func ompProofChildrenByParent() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status")); err == nil && parentOf(string(status)) == self {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

//nolint:paralleltest // t.Setenv gives the reentered proof its writer's lock path.
func TestTheProofsOmpHomeWaitsForABrowserChildWithoutHome(t *testing.T) {
	checkTheProofsOmpHomeEndsADetachedWriter(t)
}

//nolint:paralleltest // t.Setenv gives the reentered proof its writer's lock path and its supervisor the scan by parent.
func TestTheProofsOmpHomeFindsADetachedWriterByItsParent(t *testing.T) {
	if ompProofHome == "" {
		t.Setenv(ompProofByParentEnv, "1")
	}
	checkTheProofsOmpHomeEndsADetachedWriter(t)
}

func checkTheProofsOmpHomeEndsADetachedWriter(t *testing.T) {
	t.Helper()
	lock := ompProofLock
	if ompProofHome == "" {
		lock = filepath.Join(t.TempDir(), "writer.lock")
		t.Setenv(ompProofControlLock, lock)
	}
	runOwnedOmpProof(t, func(root string) {
		ready, childOut, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer ready.Close()
		broker := exec.CommandContext(testwait.Context(t), "sh", "-c", `env -u HOME sh -c 'set -e; : >"$1/Preferences"; exec 9>"$2"; flock -x 9; echo ready; exec sleep 3600' writer "$1" "$2" &`, "broker", root, lock)
		broker.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		broker.Cancel = func() error { return syscall.Kill(-broker.Process.Pid, syscall.SIGKILL) }
		broker.Stdout, broker.Stderr = childOut, os.Stderr
		err = broker.Run()
		_ = childOut.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := ready.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(ready).ReadString('\n')
		if err != nil {
			t.Fatalf("wait for the detached profile writer: %v", err)
		}
		if line != "ready\n" {
			t.Fatalf("expected the writer to lock its file, got %q", line)
		}
		checkOmpProofWriterLock(t, lock, unix.EWOULDBLOCK)
	})
	if ompProofHome == "" {
		checkOmpProofWriterLock(t, lock, nil)
	}
}

func checkOmpProofWriterLock(t *testing.T, lock string, want error) {
	t.Helper()
	file, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, want) {
		t.Fatalf("lock the detached profile writer's file: got %v, want %v", err, want)
	}
}

func takeDownOmpHome(t *testing.T, home string) {
	t.Helper()
	left, err := endProcessesUnderHome(home, 10*time.Second)
	if err != nil {
		t.Errorf("end the processes still running under %s: %v", home, err)
	}
	if len(left) != 0 {
		t.Errorf("%d process(es) ran under %s after its teardown's 10s window ended: %v", len(left), home, left)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the run's Oh My Pi home %s: %v", home, err)
	}
}

func endProcessesUnderHome(home string, within time.Duration) ([]int, error) {
	deadline := time.Now().Add(within)
	var killed []heldProcess
	defer func() {
		for _, p := range killed {
			_ = unix.Close(p.fd)
		}
	}()
	var left []int
	var refused error
	for {
		late := !time.Now().Before(deadline)
		held, err := holdProcessesUnderHome(home)
		if err != nil {
			return nil, err
		}
		fresh := notKilled(held, killed)
		if len(fresh) == 0 {
			break
		}
		for _, p := range fresh {
			killed = append(killed, p)
			err := unix.PidfdSendSignal(p.fd, unix.SIGKILL, nil, 0)
			if err != nil && !errors.Is(err, unix.ESRCH) {
				refused = errors.Join(refused, fmt.Errorf("SIGKILL process %d: %w", p.pid, err))
			}
			if late {
				left = append(left, p.pid)
			}
		}
		if late {
			break
		}
	}
	for _, p := range killed {
		_ = pidfdExitedBy(p.fd, deadline)
	}
	return left, refused
}

func notKilled(held, killed []heldProcess) []heldProcess {
	var fresh []heldProcess
	for _, p := range held {
		if slices.ContainsFunc(killed, func(k heldProcess) bool { return k.pid == p.pid && !pidfdExitedBy(k.fd, time.Time{}) }) {
			_ = unix.Close(p.fd)
			continue
		}
		fresh = append(fresh, p)
	}
	return fresh
}

type heldProcess struct {
	pid int
	fd  int
}

func holdProcessesUnderHome(home string) ([]heldProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
	want := []byte("HOME=" + home)
	var held []heldProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		fd, err := unix.PidfdOpen(pid, 0)
		if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EINVAL) {
			continue
		}
		if err != nil {
			for _, p := range held {
				_ = unix.Close(p.fd)
			}
			return nil, fmt.Errorf("hold process %d: %w", pid, err)
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil || !hasEnvPair(environ, want) || pidfdExitedBy(fd, time.Time{}) {
			_ = unix.Close(fd)
			continue
		}
		held = append(held, heldProcess{pid: pid, fd: fd})
	}
	return held, nil
}

func hasEnvPair(environ, want []byte) bool {
	for _, pair := range bytes.Split(environ, []byte{0}) {
		if bytes.Equal(pair, want) {
			return true
		}
	}
	return false
}

func pidfdExitedBy(fd int, deadline time.Time) bool {
	exited := false
	testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 0)
		exited = err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
		return exited || err != nil && !errors.Is(err, unix.EINTR)
	})
	return exited
}

func TestAnOmpHomesTeardownCountsOnlyAProcessThatCanStillRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		within time.Duration
		start  func(t *testing.T, home string) (int, func(t *testing.T))
		left   bool
	}{
		{name: "a killed process that its tracer holds in its exit", within: 2 * time.Second, start: startHeldInItsExit},
		{name: "a process that runs when the window ends", start: startUnderHome, left: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			pid, ended := row.start(t, home)
			defer ended(t)
			began := time.Now()
			left, err := endProcessesUnderHome(home, row.within)
			if err != nil {
				t.Fatalf("end the processes under %s: %v", home, err)
			}
			if took := time.Since(began); took < row.within {
				t.Errorf("the teardown of %s returned after %v, before its window of %v ended", home, took, row.within)
			}
			var want []int
			if row.left {
				want = []int{pid}
			}
			if !slices.Equal(left, want) {
				t.Errorf("the teardown of %s counts %v as still running, want %v", home, left, want)
			}
		})
	}
}

func startHeldInItsExit(t *testing.T, home string) (int, func(t *testing.T)) {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	fd := -1
	pid, err := syscall.ForkExec(sleep, []string{"sleep", "3600"}, &syscall.ProcAttr{
		Env: []string{"HOME=" + home},
		Sys: &syscall.SysProcAttr{Ptrace: true, PidFD: &fd},
	})
	if err == nil && fd < 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		err = errors.New("the kernel gave no pidfd")
	}
	if err != nil {
		runtime.UnlockOSThread()
		t.Fatalf("start %s traced under %s: %v", sleep, home, err)
	}
	var status syscall.WaitStatus
	_, err = syscall.Wait4(pid, &status, syscall.WALL, nil)
	if err == nil && !status.Stopped() {
		_ = unix.Close(fd)
		runtime.UnlockOSThread()
		t.Fatalf("traced process %d ended before its first stop: status %#x", pid, uint32(status))
	}
	if err == nil {
		err = syscall.PtraceSetOptions(pid, unix.PTRACE_O_TRACEEXIT)
	}
	if err == nil {
		err = syscall.PtraceCont(pid, 0)
	}
	if err != nil {
		_, _ = endTracee(pid, fd, status.Stopped())
		_ = unix.Close(fd)
		runtime.UnlockOSThread()
		t.Fatalf("trace process %d to its exit: %v", pid, err)
	}
	return pid, func(t *testing.T) {
		defer runtime.UnlockOSThread()
		defer func() { _ = unix.Close(fd) }()
		var held syscall.WaitStatus
		var got int
		var err error
		testwait.Holds(10*time.Second, testwait.Poll, func() bool {
			got, err = syscall.Wait4(pid, &held, syscall.WALL|syscall.WNOHANG, nil)
			return err != nil || got == pid
		})
		if err == nil && got == pid && !held.Stopped() {
			t.Errorf("traced process %d ended before its tracer let it go: status %#x", pid, uint32(held))
			return
		}
		inExit := err == nil && got == pid && held.TrapCause() == unix.PTRACE_EVENT_EXIT
		if !inExit {
			t.Errorf("traced process %d is not held in its exit after the teardown: wait4 = %d, %v, status %#x", pid, got, err, uint32(held))
		}
		ended, err := endTracee(pid, fd, inExit)
		if err != nil || !ended.Signaled() || ended.Signal() != syscall.SIGKILL {
			t.Errorf("traced process %d ended with status %#x, %v, want death by SIGKILL", pid, uint32(ended), err)
		}
	}
}

func endTracee(pid, fd int, stopped bool) (syscall.WaitStatus, error) {
	_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	var status syscall.WaitStatus
	for {
		if stopped {
			if err := syscall.PtraceCont(pid, 0); err != nil {
				return status, err
			}
		}
		if _, err := syscall.Wait4(pid, &status, syscall.WALL, nil); err != nil {
			return status, err
		}
		if stopped = status.Stopped(); !stopped {
			return status, nil
		}
	}
}

func startUnderHome(t *testing.T, home string) (int, func(t *testing.T)) {
	t.Helper()
	cmd := exec.Command("sleep", "3600")
	cmd.Env = []string{"HOME=" + home}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid, func(t *testing.T) {
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		var err error
		if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
			select {
			case err = <-exited:
				return true
			default:
				return false
			}
		}) {
			_ = cmd.Process.Kill()
			<-exited
			t.Errorf("process %d still ran 10 s after the teardown, which did not kill it", cmd.Process.Pid)
			return
		}
		if cmd.ProcessState == nil {
			t.Errorf("wait for process %d: %v", cmd.Process.Pid, err)
			return
		}
		if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Errorf("process %d ended with %v, want death by the teardown's SIGKILL", cmd.Process.Pid, err)
		}
	}
}
