package atefake

import (
	"context"
	"io/fs"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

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

	realReadDir := procReadDir
	t.Cleanup(func() { procReadDir = realReadDir })
	procReadDir = func(name string) ([]fs.DirEntry, error) {
		if strings.HasSuffix(name, "/task") {
			return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.ESRCH}
		}
		return realReadDir(name)
	}
	members, err := processGroupMembers(context.Background(), pgid)
	if err != nil {
		t.Fatalf("scan of a group whose member exited: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf("members = %+v, want none: the member exited during the scan", members)
	}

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
