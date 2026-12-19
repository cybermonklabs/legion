//go:build linux && e2e

// The teardown of the Oh My Pi home a live proof's panes run under. It is
// Linux's: it reads each process's environment from /proc and holds each by a pidfd, as
// internal/memoryguard's kill_linux.go holds the process it ends. Every live proof that drives
// real panes runs on Linux alone, and the counterpart on any other platform removes the home and
// ends nothing (omphome_other_test.go), so this package still builds where the proofs cannot run.
package daemon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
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
