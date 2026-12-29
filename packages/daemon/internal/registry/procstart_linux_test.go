package registry

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAnExitedUnreapedProcessIsNotAlive(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "kill -STOP $$; exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	waitFor := func(what string, options int) {
		t.Helper()
		var err error
		testwait.Returns(t, what, func() {
			var info unix.Siginfo
			for err = unix.EINTR; err == unix.EINTR; {
				err = unix.Waitid(unix.P_PID, pid, &info, options|unix.WNOWAIT, nil)
			}
		})
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
	}
	waitFor("the shell to stop itself", unix.WSTOPPED)
	start, err := ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	entry := Entry{PID: pid, ProcessStart: start}
	if !Alive(entry) {
		t.Fatal("stopped process was not alive")
	}
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	waitFor("the shell to exit, left unreaped", unix.WEXITED)
	if Alive(entry) {
		t.Fatal("exited but unreaped process reported alive")
	}
}

func TestProcessStartReadsTheKernelStartField(t *testing.T) {
	pid := os.Getpid()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	end := strings.LastIndexByte(string(stat), ')')
	if end < 0 {
		t.Fatal("stat has no command terminator")
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		t.Fatal("stat has no field 22")
	}
	want := "linux:" + strings.TrimSpace(string(boot)) + ":" + fields[19]
	got, err := ProcessStart(pid)
	if err != nil || got != want {
		t.Fatalf("start = %q, %v; want %q", got, err, want)
	}
}
