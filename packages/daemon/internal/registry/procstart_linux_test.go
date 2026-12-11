package registry

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAnExitedUnreapedProcessIsNotAlive(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "kill -STOP $$; exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	path := "/proc/" + strconv.Itoa(cmd.Process.Pid) + "/stat"
	waitState := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			stat, err := os.ReadFile(path)
			if err == nil {
				end := strings.LastIndexByte(string(stat), ')')
				if end >= 0 {
					fields := strings.Fields(string(stat[end+1:]))
					if len(fields) > 0 && fields[0] == want {
						return
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("process did not reach state %s", want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitState("T")
	start, err := ProcessStart(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	entry := Entry{PID: cmd.Process.Pid, ProcessStart: start}
	if !Alive(entry) {
		t.Fatal("stopped process was not alive")
	}
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	waitState("Z")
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
