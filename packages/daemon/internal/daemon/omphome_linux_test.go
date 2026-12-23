//go:build e2e

// The teardown of the Oh My Pi home a live proof's panes run under, and its control. It is
// Linux's: it reads each process's environment from /proc and holds each by a pidfd, as
// internal/memoryguard's kill_linux.go holds the process it ends. Every live proof that drives
// real panes runs on Linux alone, and the counterpart on any other platform removes the home and
// ends nothing (omphome_other_test.go), so this package still builds where the proofs cannot run.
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
	if err := drainOmpProofChildren(time.Now().Add(10 * time.Second)); err != nil {
		return errors.Join(proofErr, fmt.Errorf("leave Oh My Pi home %s in place: %w", home, err))
	}
	if err := os.RemoveAll(home); err != nil {
		return errors.Join(proofErr, fmt.Errorf("remove the stopped proof's Oh My Pi home %s: %w", home, err))
	}
	return proofErr
}

func drainOmpProofChildren(deadline time.Time) error {
	for {
		pid, err := unix.Wait4(-1, nil, unix.WNOHANG|unix.WALL, nil)
		switch {
		case errors.Is(err, unix.ECHILD):
			return nil
		case errors.Is(err, unix.EINTR):
			continue
		case err != nil:
			return err
		}
		if !time.Now().Before(deadline) {
			return errors.New("the proof still owns children after shutdown")
		}
		if pid != 0 {
			continue
		}
		if err := killOmpProofChildren(); err != nil {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func killOmpProofChildren() error {
	const tasks = "/proc/self/task"
	threads, err := os.ReadDir(tasks)
	if err != nil {
		return err
	}
	for _, thread := range threads {
		children, err := os.ReadFile(filepath.Join(tasks, thread.Name(), "children"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for child := range strings.FieldsSeq(string(children)) {
			pid, err := strconv.Atoi(child)
			if err != nil || pid <= 0 {
				return fmt.Errorf("invalid child PID %q", child)
			}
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
	}
	return nil
}

//nolint:paralleltest // t.Setenv gives the reentered proof its writer's lock path.
func TestTheProofsOmpHomeWaitsForABrowserChildWithoutHome(t *testing.T) {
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
		t.Errorf("%d process(es) still run under %s after SIGKILL: %v", len(left), home, left)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the run's Oh My Pi home %s: %v", home, err)
	}
}

func endProcessesUnderHome(home string, within time.Duration) ([]int, error) {
	deadline := time.Now().Add(within)
	for {
		held, err := holdProcessesUnderHome(home)
		if err != nil {
			return nil, err
		}
		if len(held) == 0 {
			return nil, nil
		}
		for _, p := range held {
			_ = unix.PidfdSendSignal(p.fd, unix.SIGKILL, nil, 0)
		}
		var left []int
		for _, p := range held {
			if !pidfdExitedBy(p.fd, deadline) {
				left = append(left, p.pid)
			}
			_ = unix.Close(p.fd)
		}
		if len(left) != 0 || !time.Now().Before(deadline) {
			return left, nil
		}
	}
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
	want := []byte("HOME=" + home)
	var held []heldProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			continue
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
	for {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 0)
		if err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0 {
			return true
		}
		if err != nil && !errors.Is(err, unix.EINTR) {
			return false
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}
