package atefake

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stop ends a cgroup through cgroup.kill, which Linux added in 5.14. A start
// must not put the actor's process in a cgroup that has no cgroup.kill: a
// configured cgroup root is refused, and a found one is left for the process
// group. A plain directory stands for such a cgroup.
func TestStartInCgroupNeedsCgroupKill(t *testing.T) {
	for _, row := range []struct {
		name     string
		required bool
	}{
		{"configured root", true},
		{"found root", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			cmd := exec.Command("true")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			group, err := startInCgroupAt(cmd, root, "x", row.required)
			started := cmd.Process != nil
			if started {
				_ = cmd.Wait()
			}
			if row.required && (err == nil || !strings.Contains(err.Error(), "cgroup.kill") || started) {
				t.Fatalf("group %q, started %t, error %v; want a refusal that names cgroup.kill, before the start", group, started, err)
			}
			if !row.required && (err != nil || group != "" || !started) {
				t.Fatalf("group %q, started %t, error %v; want the process started outside a cgroup", group, started, err)
			}
			if _, err := os.Stat(filepath.Join(root, "atefake-x")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the start left its cgroup directory: %v", err)
			}
		})
	}
}

// A process that exits after the scan lists it makes its /proc reads fail with ESRCH, not
// ENOENT. The scan skips that process and keeps every other error.
func TestProcessGroupMembersSkipsAProcessThatExitsDuringTheScan(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	pgid := cmd.Process.Pid
	if err := syscall.Kill(pgid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		state, _, err := readTaskStat("/proc/" + strconv.Itoa(pgid) + "/stat")
		if err != nil {
			t.Fatal(err)
		}
		if stoppedTask(state) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d did not stop: state %c", pgid, state)
		}
		time.Sleep(10 * time.Millisecond)
	}

	realReadDir, realReadFile := procReadDir, procReadFile
	t.Cleanup(func() { procReadDir, procReadFile = realReadDir, realReadFile })
	stat := "/proc/" + strconv.Itoa(pgid) + "/stat"
	for _, row := range []struct {
		read  string
		fault func()
	}{
		{"task directory", func() {
			procReadDir = func(name string) ([]fs.DirEntry, error) {
				if strings.HasSuffix(name, "/task") {
					return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.ESRCH}
				}
				return realReadDir(name)
			}
		}},
		{"stat", func() {
			procReadFile = func(name string) ([]byte, error) {
				if name == stat {
					return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.ESRCH}
				}
				return realReadFile(name)
			}
		}},
	} {
		t.Run(row.read, func(t *testing.T) {
			procReadDir, procReadFile = realReadDir, realReadFile
			row.fault()
			members, err := processGroupMembers(context.Background(), pgid)
			if err != nil {
				t.Fatalf("scan of a group whose member exited: %v", err)
			}
			if len(members) != 0 {
				t.Fatalf("members = %+v, want none: the member exited during the scan", members)
			}
		})
	}
	procReadFile = realReadFile

	procReadDir = func(name string) ([]fs.DirEntry, error) {
		if strings.HasSuffix(name, "/task") {
			return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EACCES}
		}
		return realReadDir(name)
	}
	if _, err := processGroupMembers(context.Background(), pgid); err == nil {
		t.Fatal("scan with EACCES on a task directory returned no error")
	}
}

// A process that exits while frozen reads its /proc files can make a read
// answer ESRCH. frozen then reports the process as not frozen, as for ENOENT.
func TestFrozenSeesAProcessThatExitsDuringItsReads(t *testing.T) {
	for _, file := range []string{"stat", "cgroup"} {
		t.Run(file, func(t *testing.T) {
			realReadFile := readProcessFile
			t.Cleanup(func() { readProcessFile = realReadFile })
			faulted := false
			readProcessFile = func(name string) ([]byte, error) {
				if strings.HasSuffix(name, "/"+file) {
					faulted = true
					return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.ESRCH}
				}
				return realReadFile(name)
			}
			if frozen(t, os.Getpid()) {
				t.Fatal("a process whose /proc read answered ESRCH reads as frozen")
			}
			if !faulted {
				t.Fatalf("frozen did not read /proc/<pid>/%s", file)
			}
		})
	}
}
