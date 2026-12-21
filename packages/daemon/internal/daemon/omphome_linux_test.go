//go:build linux && e2e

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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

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
// HOME in /proc/<pid>/environ identifies the proof's detached broker. A Chromium
// child can write under the browser profile without exposing that environment:
// it may drop HOME or make its environment unreadable. Hold those descendants
// by their process IDs before signalling the broker, while the links still exist.
func takeDownOmpHome(t *testing.T, home string) {
	t.Helper()
	left, err := endProcessesUnderHome(home, 10*time.Second)
	if err != nil {
		t.Errorf("end the processes still running under %s: %v", home, err)
		return
	}
	if len(left) != 0 {
		t.Errorf("%d process(es) still run under %s after SIGKILL: %v", len(left), home, left)
		return
	}
	if err := os.RemoveAll(home); err != nil {
		t.Errorf("remove the run's Oh My Pi home %s: %v", home, err)
	}
}

// endProcessesUnderHome kills the proof's processes and waits for each pidfd
// to report exit. A PID reused after a scan cannot receive the signal.
// It scans again to catch processes started during shutdown.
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

// holdProcessesUnderHome holds the processes whose HOME matches and their
// descendants. The caller closes the returned pidfds. Open every pidfd before
// reading parent links, and check both ends of a link after reading it, so a
// recycled PID cannot attach an unrelated child to the proof.
func holdProcessesUnderHome(home string) ([]heldProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	want := []byte("HOME=" + home)
	type process struct {
		fd, parent int
		owned      bool
	}
	live := make(map[int]process)
	self := os.Getpid()
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			continue
		}
		live[pid] = process{fd: fd}
	}
	for pid, p := range live {
		dir := "/proc/" + strconv.Itoa(pid) + "/"
		environ, _ := os.ReadFile(dir + "environ")
		p.owned = hasEnvPair(environ, want)
		if !p.owned {
			status, _ := os.ReadFile(dir + "status")
			ppid := parentOf(string(status))
			if parent, ok := live[ppid]; ok && !pidfdExitedBy(parent.fd, time.Time{}) {
				p.parent = ppid
			}
		}
		if pidfdExitedBy(p.fd, time.Time{}) {
			_ = unix.Close(p.fd)
			delete(live, pid)
			continue
		}
		live[pid] = p
	}
	for changed := true; changed; {
		changed = false
		for pid, p := range live {
			if !p.owned && live[p.parent].owned {
				p.owned = true
				live[pid] = p
				changed = true
			}
		}
	}
	var held []heldProcess
	for pid, p := range live {
		if p.owned {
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

func TestTheProofsOmpHomeWaitsForABrowserChildWithoutHome(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "omp-home")
	profile := filepath.Join(home, ".omp", "profiles", "proof", "run", "daemons", "omp.browser.headless.profile", "Default")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	ready, pipeWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	broker := exec.Command("bash", "-c", `env -u HOME bash -c 'set -e; : >"$1/Preferences"; echo "$$"; sleep 3600; :' writer "$1" & wait`, "broker", profile)
	broker.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	broker.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	broker.Stdout, broker.Stderr = pipeWriter, os.Stderr
	err = broker.Start()
	pipeWriter.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The unreaped broker PID still identifies our own process group.
		_ = syscall.Kill(-broker.Process.Pid, syscall.SIGKILL)
		_ = broker.Wait()
	})
	if err := ready.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil {
		t.Fatalf("wait for the profile writer: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 0 {
		t.Fatalf("get the profile writer PID from %q: %v", line, err)
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	environ, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil || hasEnvPair(environ, []byte("HOME="+home)) || pidfdExitedBy(fd, time.Time{}) {
		t.Fatalf("control: expected a live profile writer without the test HOME, environment read error: %v", err)
	}

	takeDownOmpHome(t, home)

	if !pidfdExitedBy(fd, time.Time{}) {
		t.Fatalf("profile writer %d was still running after home cleanup", pid)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("stat Oh My Pi home after cleanup: %v; want it gone", err)
	}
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
