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
)

const (
	ompProofSupervisorEnv = "LEGION_TEST_OMP_PROOF_SUPERVISOR"
	ompProofHomeEnv       = "LEGION_TEST_OWNED_OMP_HOME"
	ompProofControlLock   = "LEGION_TEST_OMP_PROOF_CONTROL_LOCK"
)

// Capture these before TestMain installs its environment guard.
var ompProofHome = os.Getenv(ompProofHomeEnv)
var ompProofLock = os.Getenv(ompProofControlLock)

func init() {
	if os.Getenv(ompProofSupervisorEnv) != "1" {
		return
	}
	// Do not start any Go test fixtures in the supervisor. The worker
	// owns those Cmd.Wait calls until the worker itself has exited.
	if err := superviseOmpProof(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Run the proof in a process group of its own, with a supervisor that adopts
// detached browsers even after their parent exits.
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
	if deadline, ok := t.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatal("the proof deadline expired before the supervisor started")
		}
		args = append(args, "-test.timeout="+remaining.String())
	}
	cmd := exec.Command(self, args...)
	// The parent already entered the runfiles package directory. Only the
	// outer test binary runs the whole chain and checks its final receipt.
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
	// No Go test owns this directory. A failed drain must leave it alone.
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

// After the proof has stopped its own services and panes, kill any direct
// children it still owns. When a child dies its descendants are adopted here
// too, even if they changed session or forked during shutdown. Only the
// kernel's ECHILD permits removal; an empty /proc read does not.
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
	// Linux lists the direct children of each thread separately. Confirm
	// each is still our child through the pidfd before sending a signal.
	for _, thread := range threads {
		children, err := os.ReadFile(filepath.Join(tasks, thread.Name(), "children"))
		if errors.Is(err, os.ErrNotExist) {
			continue // A thread can exit while we read its entries.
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
		// Only the reentered proof runs this part of the test.
		ready, childOut, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer ready.Close()
		// The broker starts a new session and exits while its writer runs.
		// The writer is already an orphan and cannot be found through it.
		broker := exec.Command("sh", "-c", `env -u HOME sh -c 'set -e; : >"$1/Preferences"; exec 9>"$2"; flock -x 9; echo ready; exec sleep 3600' writer "$1" "$2" &`, "broker", root, lock)
		broker.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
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

// takeDownOmpHome ends every process still running under the Oh My Pi home a proof's panes ran
// in, and removes that home, before the work directory it sits in is removed. installProofPlugins
// registers it, and every proof builds its runtime after calling that (newLocalRuntime), so
// t.Cleanup's last-registered-first order runs it after the runtime has killed every pane's
// process group and before t.TempDir's own removal of the work directory.
//
// The runtime's kill is not enough on its own. Oh My Pi starts a daemon broker of its own in a
// session of its own, recorded under `.omp/profiles/<profile>/run/daemons`, which no kill of a
// pane's process group reaches. When its runtime directory goes it writes its own log and a daemon
// record back under the profile, so a removal of the work directory that runs while it lives can
// find a directory refilled behind it and fail with `directory not empty` after every check of
// the run has passed.
//
// What it ends is every process whose HOME is this home, read from the process itself
// (/proc/<pid>/environ) rather than from a list of what was started: a pane's environment names
// it (localRuntime.paneEnvironment), and so does anything a pane starts, however it detaches. A
// process can still carry no readable HOME: it may drop it, or hide its environment by not being
// dumpable, as the headless browser's helpers are. So every descendant of a process HOME names is
// ended too, read from each process's parent (/proc/<pid>/status), which any process can read.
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

// endProcessesUnderHome SIGKILLs every live process whose HOME is home and every descendant of
// one, this one aside, and waits up to within for each to exit, then looks again, since a process
// killed while it started another leaves that one behind. Each is signalled and waited on through
// the pidfd it was held by when it was read (holdProcessesUnderHome), so the signal reaches that
// process or none: a pid the kernel gave another process since the read is never signalled. It
// answers the pids still alive at the end, none for a home nothing runs under, and an error only
// where /proc cannot be read at all.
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
			// ESRCH is a process that exited after it was held: nothing is left to end.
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

// heldProcess is a process held by a pidfd, with the pid it had when it was held.
type heldProcess struct {
	pid int
	fd  int
}

// holdProcessesUnderHome holds by a pidfd every live process whose environment holds exactly
// HOME=home, and every live descendant of one, this process aside; the caller closes each fd.
// Each pidfd is opened before the process's parent and environment are read, and the process is
// asked whether it has exited after the reads: one that has not held its pid from the open to that
// answer, so the reads were its own. The descendants are found from the parents read in this one
// pass, before anything is signalled, so a child is held while its parent still names it. One
// that exited, and one whose parent cannot be read, are not held.
func holdProcessesUnderHome(home string) ([]heldProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	want := []byte("HOME=" + home)
	type process struct {
		fd, parent int
		home       bool
	}
	live := map[int]process{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			continue
		}
		status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status"))
		environ, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil || pidfdExitedBy(fd, time.Time{}) {
			_ = unix.Close(fd)
			continue
		}
		parent := parentOf(string(status))
		live[pid] = process{fd: fd, parent: parent, home: hasEnvPair(environ, want)}
	}
	under := map[int]bool{}
	for pid, p := range live {
		if p.home {
			under[pid] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for pid, p := range live {
			if !under[pid] && under[p.parent] {
				under[pid] = true
				grew = true
			}
		}
	}
	var held []heldProcess
	for pid, p := range live {
		if under[pid] {
			held = append(held, heldProcess{pid: pid, fd: p.fd})
		} else {
			_ = unix.Close(p.fd)
		}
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

// pidfdExitedBy is whether the process fd holds has exited by deadline, which its pidfd shows by
// reading readable; a zero deadline asks once without waiting. It polls in short slices rather
// than once for the whole wait, as the memory guard's live proof does, since not every sandbox
// wakes a poll that waits on a pidfd.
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

// pidsUnderHome is the pids of holdProcessesUnderHome, with each pidfd closed: what a test reads
// to ask whether anything still runs under a home.
func pidsUnderHome(home string) ([]int, error) {
	held, err := holdProcessesUnderHome(home)
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(held))
	for _, p := range held {
		pids = append(pids, p.pid)
		_ = unix.Close(p.fd)
	}
	return pids, nil
}

// A process a proof's pane left behind in a session of its own, as Oh My Pi's daemon broker is,
// writes under the Oh My Pi home while the work directory is being removed, and leaves it
// `directory not empty`: a run whose every check passed then fails at its teardown. The control
// is the first half of this test, which must see that removal fail while such a process runs;
// an instrument that cannot see it would report the second half clean without proving anything.
// takeDownOmpHome is then the whole fix: the process is gone and the home with it.
func TestAProcessOutsideEveryPaneGroupDoesNotOutliveTheProofsOmpHome(t *testing.T) {
	// It runs beside the others: what it ends is matched on HOME being exactly the home below,
	// which is this test's own t.TempDir, so no process of another test is ever signalled; its
	// reads of /proc change nothing; and it sets no environment of the process, running its
	// writer with an environment of its own.
	t.Parallel()
	home := filepath.Join(t.TempDir(), "omp-home")
	profile := filepath.Join(home, ".omp", "profiles", "legion-proof")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	// Setsid puts it in a session of its own, so no kill of a process group the runtime started
	// reaches it, which is how the broker outlived killEverything. It writes under the profile
	// without pause, as the broker wrote its log and its daemon record on the way out.
	writer := exec.Command("bash", "-c", `while :; do d="$HOME/.omp/profiles/legion-proof/run/daemons/$RANDOM"; mkdir -p "$d" && : >"$d/meta.json"; done`)
	writer.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	writer.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Through the process handle Go holds, which is the test's own unreaped child, so it can
		// reach no other process.
		_ = writer.Process.Kill()
		_ = writer.Wait()
	})
	running := func() []int {
		pids, err := pidsUnderHome(home)
		if err != nil {
			t.Fatal(err)
		}
		return pids
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(running()) == 0 {
		if !time.Now().Before(deadline) {
			t.Fatal("the writer never showed up under this home: the control cannot run, and nothing here is proved")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The writer must be seen recreating before the removal is measured: a removal that succeeds
	// only because the writer had not written yet proves nothing either way, so this waits for the
	// fault rather than counting attempts. Where it never comes, the test says it could not see
	// the fault and fails, which is the one answer a control may give besides catching it.
	var refused error
	for deadline = time.Now().Add(30 * time.Second); refused == nil && time.Now().Before(deadline); {
		entries, err := os.ReadDir(filepath.Join(profile, "run", "daemons"))
		if err != nil || len(entries) == 0 {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		refused = os.RemoveAll(home)
	}
	if refused == nil {
		t.Fatal("control: removing the home while the writer runs never failed in 30 s, so this test cannot see the fault it is for")
	}
	if !strings.Contains(refused.Error(), "directory not empty") {
		t.Fatalf("control: removing the home failed with %v, want the teardown's own `directory not empty`", refused)
	}
	t.Logf("control: %v", refused)

	takeDownOmpHome(t, home)

	if left := running(); len(left) != 0 {
		t.Fatalf("%v still run under %s after the teardown", left, home)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("stat %s after the teardown = %v, want it gone", home, err)
	}
	if err := os.RemoveAll(home); err != nil {
		t.Fatalf("removing the home after the teardown = %v, want it to succeed as t.TempDir's own removal must", err)
	}
}

// A process the broker starts can carry no HOME of the home in an environment this process can
// read: it may have dropped HOME, or hidden its environment by not being dumpable, as Chromium's
// sandboxed helpers are, so /proc/<pid>/environ cannot be read. The headless browser's helpers
// write the profile's Default directory; on GitHub's runner one outlived the teardown and left the
// proof's home `directory not empty` (omp.browser.headless.profile/Default, run 49837790783) after
// every check had passed. Such a process is still a descendant of a process whose HOME is the
// home. This test starts that shape: a parent whose HOME is the home, in a session of its own, and
// its child, with an environment naming no HOME, writing under the profile without pause. The
// teardown must end the child as well as the parent.
func TestADescendantWithoutTheHomeDoesNotOutliveTheProofsOmpHome(t *testing.T) {
	// It runs beside the others: what it ends is matched on this test's own t.TempDir, and the
	// child it starts descends from a process whose HOME is that directory.
	t.Parallel()
	dir := t.TempDir()
	home := filepath.Join(dir, "omp-home")
	profile := filepath.Join(home, ".omp", "profiles", "legion-proof")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "child.pid")
	parent := exec.Command("bash", "-c",
		`env -i PATH="$PATH" bash -c 'while :; do d="$1/run/daemons/$RANDOM"; mkdir -p "$d" && : >"$d/meta.json"; done' writer "$PROFILE" & echo $! >"$PIDFILE"; wait`)
	parent.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "PROFILE=" + profile, "PIDFILE=" + pidFile}
	parent.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	})

	var child int
	for deadline := time.Now().Add(30 * time.Second); child == 0; {
		if raw, err := os.ReadFile(pidFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
		if child == 0 {
			if !time.Now().Before(deadline) {
				t.Fatal("the parent never wrote its child's pid: the control cannot run, and nothing here is proved")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	childFD, err := unix.PidfdOpen(child, 0)
	if err != nil {
		t.Fatalf("hold the child %d: %v", child, err)
	}
	t.Cleanup(func() {
		// Through the pidfd held above, so the signal reaches the child or nothing.
		_ = unix.PidfdSendSignal(childFD, unix.SIGKILL, nil, 0)
		_ = unix.Close(childFD)
	})

	// Control: the child must be writing, and invisible to a match on HOME, before the teardown
	// runs; otherwise this test proves nothing about what the teardown ends.
	for deadline := time.Now().Add(30 * time.Second); ; {
		if entries, err := os.ReadDir(filepath.Join(profile, "run", "daemons")); err == nil && len(entries) > 0 {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatal("control: the child never wrote under the profile in 30 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(child), "environ"))
	if err != nil {
		t.Fatalf("control: read the child's environment: %v", err)
	}
	if hasEnvPair(environ, []byte("HOME="+home)) {
		t.Fatalf("control: the child's environment names HOME=%s, so it is no process without the home", home)
	}

	takeDownOmpHome(t, home)

	if !pidfdExitedBy(childFD, time.Now().Add(5*time.Second)) {
		t.Fatalf("the child %d, whose environment names no HOME, still runs after the teardown", child)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("stat %s after the teardown = %v, want it gone", home, err)
	}
}
