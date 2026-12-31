package builder

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// diskWalkScratch returns an empty scratch directory in the form the sampler
// gives openDiskAllocation (absolute, symbolic links resolved) and the prefix
// the walk matches descriptor targets against.
func diskWalkScratch(t *testing.T) (string, string) {
	t.Helper()
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return scratch, scratch + string(filepath.Separator)
}

// diskTestProcessState reads the state letter of a process (proc(5),
// /proc/<pid>/stat field 3) without the code under test.
func diskTestProcessState(t *testing.T, pid int) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
	if len(fields) == 0 {
		t.Fatalf("process %d stat has no state: %q", pid, text)
	}
	return fields[0]
}

// startUnreapedChild starts a child that exits at once, and waits for that
// exit with WNOWAIT, which does not reap the child. The child stays a zombie
// until the cleanup reaps it.
func startUnreapedChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	pid := cmd.Process.Pid
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EINTR) {
			t.Fatalf("wait for child %d to exit without reaping it: %v", pid, err)
		}
	}
	if state := diskTestProcessState(t, pid); state != "Z" {
		t.Fatalf("child %d exited but is not an unreaped zombie: state %q", pid, state)
	}
	return pid
}

// denyDescriptorDirectory makes the walk's read of the descriptor directory of
// pid fail with EACCES, as procfs does for a process the reader may not
// inspect. The cleanup restores the real read.
func denyDescriptorDirectory(t *testing.T, pid int) {
	t.Helper()
	denied := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	read := readDiskDescriptorDirectory
	t.Cleanup(func() { readDiskDescriptorDirectory = read })
	readDiskDescriptorDirectory = func(name string) ([]os.DirEntry, error) {
		if name == denied {
			return nil, &fs.PathError{Op: "open", Path: name, Err: unix.EACCES}
		}
		return read(name)
	}
}

func TestDiskWalkSkipsUnreapedChild(t *testing.T) {
	scratch, prefix := diskWalkScratch(t)
	pid := startUnreapedChild(t)
	_, readErr := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "fd"))
	t.Logf("euid %d reads the descriptor directory of unreaped child %d: error %v", os.Geteuid(), pid, readErr)
	process, err := readDiskProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if files, partial := process.openFiles(prefix); partial || len(files) != 0 {
		t.Errorf("unreaped child: %d scratch files, incomplete %v; want no files and a complete walk", len(files), partial)
	}
	if bytes, ok := openDiskAllocation(scratch); bytes != 0 || !ok {
		t.Errorf("walk of an empty scratch with an unreaped child = (%d, %v), want (0, true)", bytes, ok)
	}
	denyDescriptorDirectory(t, pid)
	if files, partial := process.openFiles(prefix); partial || len(files) != 0 {
		t.Errorf("unreaped child with a denied descriptor directory: %d scratch files, incomplete %v; want no files and a complete walk", len(files), partial)
	}
}

func TestDiskWalkSkipsVanishedProcess(t *testing.T) {
	_, prefix := diskWalkScratch(t)
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process, err := readDiskProcess(cmd.Process.Pid)
	if waitErr := cmd.Wait(); err != nil || waitErr != nil {
		t.Fatalf("list child %d: %v; reap it: %v", cmd.Process.Pid, err, waitErr)
	}
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(process.pid))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("reaped child %d still has a procfs entry (error %v)", process.pid, err)
	}
	if files, partial := process.openFiles(prefix); partial || len(files) != 0 {
		t.Errorf("process gone between listing and reading: %d scratch files, incomplete %v; want no files and a complete walk", len(files), partial)
	}
	denyDescriptorDirectory(t, process.pid)
	if files, partial := process.openFiles(prefix); partial || len(files) != 0 {
		t.Errorf("process gone after a denied descriptor directory: %d scratch files, incomplete %v; want no files and a complete walk", len(files), partial)
	}
}

// TestDiskWalkKeepsDeniedLiveProcessIncomplete is the control for the two
// tests above: a live process whose descriptor directory cannot be read may
// hold scratch files, so the walk stays incomplete and the bound UNKNOWN.
func TestDiskWalkKeepsDeniedLiveProcessIncomplete(t *testing.T) {
	scratch, prefix := diskWalkScratch(t)
	cmd := exec.Command("cat")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		_ = cmd.Wait()
	})
	process, err := readDiskProcess(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if state := diskTestProcessState(t, process.pid); state == "Z" || state == "X" {
		t.Fatalf("child %d reading its open input has exited: state %q", process.pid, state)
	}
	if _, partial := process.openFiles(prefix); partial {
		t.Fatalf("live child %d with a readable descriptor directory: walk incomplete, want complete", process.pid)
	}
	denyDescriptorDirectory(t, process.pid)
	if _, partial := process.openFiles(prefix); !partial {
		t.Errorf("live child %d with a denied descriptor directory: walk complete, want incomplete", process.pid)
	}
	if bytes, ok := openDiskAllocation(scratch); ok {
		t.Errorf("walk of an empty scratch with a denied live child = (%d, true), want not ok (UNKNOWN)", bytes)
	}
}
