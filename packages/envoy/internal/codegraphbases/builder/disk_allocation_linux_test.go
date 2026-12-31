package builder

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// diskExitedLeaderEnv names the file that a re-executed test binary holds open
// after its leader thread exits; see init.
const diskExitedLeaderEnv = "CODEGRAPH_BASES_TEST_EXITED_LEADER_FILE"

// diskExitedLeaderFile keeps the helper's file reachable, so that no finalizer
// closes its descriptor.
var diskExitedLeaderFile *os.File

// init makes a re-executed test binary into a process whose thread-group
// leader has exited while its other threads run on and share a descriptor
// table that holds a scratch file. Package initialization runs on the leader
// thread: the runtime locks the main goroutine to it until init returns.
// SYS_EXIT ends that thread alone (exit_group would end them all), and
// syscall.Syscall first marks the goroutine as in a system call, so the
// scheduler runs the other goroutines on other threads. The helper exits when
// its input closes.
func init() {
	path := os.Getenv(diskExitedLeaderEnv)
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = file.Write(make([]byte, 1<<20))
	}
	if err == nil {
		err = file.Sync()
	}
	if err == nil {
		_, err = fmt.Println("ready")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "exited-leader helper:", err)
		os.Exit(2)
	}
	diskExitedLeaderFile = file
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	_, _, _ = syscall.Syscall(syscall.SYS_EXIT, 0, 0, 0)
}

// startExitedLeader re-executes the test binary as the helper that init
// describes, holding path open. It returns the helper's pid once the leader
// thread has exited (state Z) and the process still has another thread.
func startExitedLeader(t *testing.T, path string) int {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), diskExitedLeaderEnv+"="+path)
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = input.Close()
		stop := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
		_ = cmd.Wait()
		stop.Stop()
	})
	pid := cmd.Process.Pid
	var ready string
	if _, err := fmt.Fscan(output, &ready); err != nil || ready != "ready" {
		t.Fatalf("helper %d did not report its scratch file held: %q, error %v", pid, ready, err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		state := diskTestProcessState(t, pid)
		if state == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper %d leader thread did not exit: state %q", pid, state)
		}
	}
	threads, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "task"))
	if err != nil || len(threads) < 2 {
		t.Fatalf("helper %d has %d threads (error %v), want its exited leader and a live thread", pid, len(threads), err)
	}
	return pid
}

// emptyDescriptorDirectory makes the walk's read of the descriptor directory
// of pid list nothing, as procfs lists it to root once the leader thread of
// pid has exited. The cleanup restores the real read.
func emptyDescriptorDirectory(t *testing.T, pid int) {
	t.Helper()
	emptied := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	read := readDiskDescriptorDirectory
	t.Cleanup(func() { readDiskDescriptorDirectory = read })
	readDiskDescriptorDirectory = func(name string) ([]os.DirEntry, error) {
		if name == emptied {
			return nil, nil
		}
		return read(name)
	}
}

// denyThreadDescriptorDirectories makes the walk's read of the descriptor
// directory of every thread of pid (/proc/<pid>/task/<tid>/fd) fail with
// EACCES. The cleanup restores the real read.
func denyThreadDescriptorDirectories(t *testing.T, pid int) {
	t.Helper()
	threads := filepath.Join("/proc", strconv.Itoa(pid), "task") + string(filepath.Separator)
	read := readDiskDescriptorDirectory
	t.Cleanup(func() { readDiskDescriptorDirectory = read })
	readDiskDescriptorDirectory = func(name string) ([]os.DirEntry, error) {
		if strings.HasPrefix(name, threads) && filepath.Base(name) == "fd" {
			return nil, &fs.PathError{Op: "open", Path: name, Err: unix.EACCES}
		}
		return read(name)
	}
}

// TestDiskWalkReadsExitedLeaderThroughLiveThread: once the leader thread of a
// process exits, the process shows state Z and procfs shows no descriptors
// for it (EACCES to a non-root reader, an empty list to root), but its other
// threads still share a live descriptor table. The walk must count the scratch
// file that table holds, and must stay incomplete when no live thread's table
// can be read. TestDiskWalkSkipsUnreapedChild is the control: an exited
// single-thread process still holds nothing.
func TestDiskWalkReadsExitedLeaderThroughLiveThread(t *testing.T) {
	scratch, prefix := diskWalkScratch(t)
	path := filepath.Join(scratch, "held")
	pid := startExitedLeader(t, path)
	var held unix.Stat_t
	if err := unix.Stat(path, &held); err != nil {
		t.Fatal(err)
	}
	if held.Blocks <= 0 {
		t.Fatalf("the helper wrote 1 MiB to its scratch file, which holds %d blocks", held.Blocks)
	}
	want := held.Blocks * 512
	entries, readErr := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "fd"))
	t.Logf("euid %d reads the descriptor directory of exited leader %d: %d entries, error %v", os.Geteuid(), pid, len(entries), readErr)
	process, err := readDiskProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	heldOnly := func(files []diskDescriptor) bool {
		for _, descriptor := range files {
			if descriptor.file.inode != (diskInode{device: held.Dev, inode: held.Ino}) || descriptor.file.blocks != held.Blocks {
				return false
			}
		}
		return len(files) > 0
	}
	for _, view := range []struct {
		name string
		hide func(*testing.T)
	}{
		{name: "procfs", hide: func(*testing.T) {}},
		{name: "leader_listed_empty", hide: func(t *testing.T) { emptyDescriptorDirectory(t, pid) }},
		{name: "leader_denied", hide: func(t *testing.T) { denyDescriptorDirectory(t, pid) }},
	} {
		t.Run(view.name, func(t *testing.T) {
			view.hide(t)
			if files, partial := process.openFiles(prefix); partial || !heldOnly(files) {
				t.Errorf("exited leader %d whose live thread holds %d bytes: %d scratch descriptors, incomplete %v; want only the held file and a complete walk", pid, want, len(files), partial)
			}
			if bytes, ok := openDiskAllocation(scratch); bytes != want || !ok {
				t.Errorf("walk of a scratch file held by an exited leader's live thread = (%d, %v), want (%d, true)", bytes, ok, want)
			}
		})
	}
	t.Run("no_thread_readable", func(t *testing.T) {
		denyDescriptorDirectory(t, pid)
		denyThreadDescriptorDirectories(t, pid)
		if files, partial := process.openFiles(prefix); !partial {
			t.Errorf("exited leader %d whose live threads cannot be read: %d scratch descriptors, walk complete; want incomplete", pid, len(files))
		}
		if bytes, ok := openDiskAllocation(scratch); ok {
			t.Errorf("walk with an exited leader whose live threads cannot be read = (%d, true), want not ok (UNKNOWN)", bytes)
		}
	})
}
